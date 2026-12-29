package main

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"log"
	"log/slog"
	stdhttp "net/http"
	"os"
	"time"

	"github.com/RainLib/open-review-platform/internal/agenttasksource"
	"github.com/RainLib/open-review-platform/internal/api"
	"github.com/RainLib/open-review-platform/internal/config"
	"github.com/RainLib/open-review-platform/internal/credentialcleanup"
	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/identity"
	"github.com/RainLib/open-review-platform/internal/observability"
	"github.com/RainLib/open-review-platform/internal/orcarouting"
	"github.com/RainLib/open-review-platform/internal/providercredentials"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/go-kratos/kratos/v2"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
)

func main() {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if err := cfg.ValidateControlAPI(); err != nil {
		log.Fatal(err)
	}
	database, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer database.Close()
	resolver, err := credentials.New(cfg, database)
	if err != nil {
		log.Fatal(err)
	}
	database.ConfigureParentReader((agenttasksource.Resolver{Resolver: resolver, AllowGitLabHTTP: cfg.GitLab.AllowHTTP}).CheckPlannerParent)

	// The API remains online during the three-container authentication mode.
	// Keep abandoned OAuth credentials bounded without a separate worker;
	// the store's row locks and installation recheck make concurrent API
	// replicas safe.
	cleanupCtx, stopCleanup := context.WithCancel(ctx)
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		(credentialcleanup.Runner{Store: database}).Run(cleanupCtx)
	}()
	defer func() {
		stopCleanup()
		<-cleanupDone
	}()
	database.ConfigureAgentDraftURLPolicy(domain.AgentDraftURLPolicy{
		GitHubPublicBaseURL: cfg.AgentTask.GitHubPublicBaseURL, GitHubPublicForAPIBaseURL: cfg.GitHub.APIURL,
		GitLabPublicBaseURL: cfg.AgentTask.GitLabPublicBaseURL, GitLabPublicForAPIBaseURL: cfg.GitLab.APIURL,
		AllowGitLabHTTP: cfg.GitLab.AllowHTTP,
	})
	authenticator, err := identity.New(ctx, cfg.Auth)
	if err != nil {
		log.Fatal(err)
	}
	mux := stdhttp.NewServeMux()
	metrics := observability.NewHTTPMetrics()
	mux.Handle("GET /metrics", metrics.PrometheusHandler(database))
	controlAPI := api.NewWithProviderAPIURLsAndProviderAuthorizationAndGitLabHTTP(database, authenticator, cfg.GitHub.Secret, cfg.GitLab.Secret, cfg.GitHub.APIURL, cfg.GitLab.APIURL, cfg.ProviderAuthorizationSecret, cfg.GitLabInstallationIdentitySecret, cfg.GitLab.AllowHTTP)
	controlAPI.SetGitLabDeploymentTokenAvailable(cfg.GitLab.DeploymentTokenAvailable)
	catalog, e := orcarouting.Load(os.Getenv("AGENT_TASK_ORCA_ROUTES"))
	if e != nil {
		log.Fatal(e)
	}
	database.ConfigureHandbackLimits(func(ctx context.Context, scope domain.OrcaRouteScope) (worktreesync.Limits, error) {
		if catalog == nil {
			return worktreesync.DefaultLimits(), nil
		}
		route := catalog[scope]
		if route == nil {
			return worktreesync.Limits{}, errors.New("missing handback route")
		}
		client, e := agentadapter.NewClient(route.Endpoint, os.Getenv(route.SecretEnv), route.Endpoint, 3*time.Second, false)
		if e != nil {
			return worktreesync.Limits{}, e
		}
		return client.HandbackLimits(ctx, scope)
	})
	if catalog != nil {
		secrets := map[string]string{}
		for _, route := range catalog {
			secrets[route.Binding] = os.Getenv(route.SecretEnv)
		}
		if cfg.AgentTask.AdapterCallbackSecret != "" || cfg.AgentTask.LeaseDuration < 15*time.Second {
			log.Fatal("use only scoped callbacks with Orca routes and a valid lease")
		}
		controlAPI.SetOrcaCallbacks(secrets, cfg.AgentTask.LeaseDuration)
	} else {
		controlAPI.SetAgentTaskAdapterCallback(cfg.AgentTask.AdapterCallbackSecret, cfg.AgentTask.LeaseDuration)
	}
	if cfg.ProviderCredentialEncryptionKey != "" {
		cipher, err := providercredentials.New(cfg.ProviderCredentialEncryptionKey)
		if err != nil {
			log.Fatal(err)
		}
		controlAPI.SetProviderOAuthCipher(cipher)
	}
	controlAPI.Register(mux)
	// Kratos defaults every HTTP request to a one-second deadline, which
	// terminates the run event stream. Disable that transport-wide deadline and
	// apply an application-aware timeout that exempts only the exact SSE route.
	server := khttp.NewServer(khttp.Address(cfg.HTTPAddress), khttp.Timeout(0))
	handler := observability.HTTPMiddleware(mux, metrics, slog.Default())
	server.HandlePrefix("/", observability.RequestTimeoutMiddleware(handler, 30*time.Second))
	app := kratos.New(
		kratos.Name("open-review-control-api"),
		kratos.Server(server),
	)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
