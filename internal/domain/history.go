package domain

// VersionHistory describes the source changes after From through To, inclusive
// of To. An empty From includes the first recorded version.
type VersionHistory struct {
	From    string         `json:"from"`
	To      string         `json:"to"`
	Summary string         `json:"summary"`
	Entries []VersionEntry `json:"entries"`
}

// VersionEntry records a milestone and any migration notes. Status describes
// the source history, never permission to install an artifact.
type VersionEntry struct {
	Version    string   `json:"version"`
	Status     string   `json:"status"`
	Summary    string   `json:"summary"`
	Migrations []string `json:"migrations,omitempty"`
}

// HistoryPage is a newest-first window on the selected archive. Total counts
// matching rows before paging. Partial identifies the bundled offline subset.
type HistoryPage struct {
	From       string         `json:"from"`
	To         string         `json:"to"`
	Summary    string         `json:"summary"`
	Entries    []VersionEntry `json:"entries"`
	NextCursor string         `json:"next_cursor,omitempty"`
	Total      int            `json:"total"`
	View       string         `json:"view"`
	Earliest   string         `json:"earliest"`
	Latest     string         `json:"latest"`
	Partial    bool           `json:"partial"`
}
