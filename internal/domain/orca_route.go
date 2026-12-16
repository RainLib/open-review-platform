package domain

import "github.com/google/uuid"

// OrcaRouteScope is always derived from the durable task, never broker input.
type OrcaRouteScope struct {
	Node         string    `json:"node,omitempty"`
	Tenant       uuid.UUID `json:"tenant_id"`
	Installation uuid.UUID `json:"installation_id"`
	Provider     Provider  `json:"provider"`
	APIBase      string    `json:"api_base_url"`
	Repository   string    `json:"repository"`
	Profile      string    `json:"executor_profile"`
	Run          string    `json:"run_id,omitempty"`
}
