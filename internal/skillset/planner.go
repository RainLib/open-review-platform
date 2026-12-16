package skillset

import "github.com/google/uuid"

const MaxPlannerBytes = 96 << 10

type PlannerRepository struct {
	InstallationID uuid.UUID `json:"installation_id"`
	Repository     string    `json:"repository"`
}

type PlannerContext struct {
	PlannerRepository
	Branch    string   `json:"branch"`
	Materials Bundle   `json:"materials"`
	Skipped   []string `json:"skipped,omitempty"`
}
