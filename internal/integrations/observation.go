package integrations

// Observation is local to the worker. A report publishes only the finding
// and fingerprint. An authorized delegate may prove individual subjects.
type Observation struct {
	Fingerprint  string
	Text         string
	Subjects     []string
	EmptySummary string
}
