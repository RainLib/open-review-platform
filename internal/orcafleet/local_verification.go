package orcafleet

import (
	"os"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// Local execution shares the operator's host. Pin one GitHub repository outside
// the route file so editing a fleet cannot opt in or broaden the deployment.
func allowLocalVerification(f Fleet, n Node) bool {
	return os.Getenv("ENVIRONMENT") == "development" &&
		os.Getenv("ORCA_LOCAL_VERIFICATION") == "true" &&
		len(f.Nodes) == 1 && f.Mode == "fixed" && f.MaxPlacements == 1 &&
		n.Name == "orca-local-verify" && n.Capacity == 1 && n.AccountLimit == 1 &&
		n.Route.Environment == "local" && n.Route.Provider == domain.ProviderGitHub &&
		n.Route.APIBase == "https://api.github.com" &&
		n.Route.Name != "" && n.Route.Name == os.Getenv("ORCA_LOCAL_VERIFICATION_REPOSITORY")
}
