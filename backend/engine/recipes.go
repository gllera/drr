package engine

// Recipe is a named {ingest, pipe, secrets} bundle feeds reference by name
// (srr db.go Recipe, with its JSON tags: the overview and `store export`
// marshal it). An empty field inherits the default recipe's value for that
// axis.
type Recipe struct {
	Ingest string   `json:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty"`
	// Secrets grants drr.yaml secret scopes to this recipe's external
	// ingest/pipe commands (SEC5: no grant anywhere ⇒ no secrets).
	Secrets []string `json:"secrets,omitempty"`
}
