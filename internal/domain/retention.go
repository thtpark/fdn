package domain

const (
	MinRetentionAgeSeconds int64 = 3600
	MaxRetentionBatchRows        = 50000
	DefaultRetentionBatch        = 5000
)

type RetentionClassSummary struct {
	Name            string `json:"name"`
	Rows            int64  `json:"rows"`
	PayloadBytes    int64  `json:"payload_bytes"`
	OldestAt        int64  `json:"oldest_at,omitempty"`
	NewestAt        int64  `json:"newest_at,omitempty"`
	FloorSequence   int64  `json:"floor_sequence,omitempty"`
	MaxSequence     int64  `json:"max_sequence,omitempty"`
	Prunable        bool   `json:"prunable"`
	Protected       int64  `json:"protected,omitempty"`
	RetentionPolicy string `json:"retention_policy"`
}

type RetentionReport struct {
	ObservedAt      int64                   `json:"observed_at"`
	DatabaseBytes   int64                   `json:"database_bytes"`
	WALBytes        int64                   `json:"wal_bytes"`
	FileStoreBytes  int64                   `json:"file_store_bytes"`
	FileStoreFiles  int64                   `json:"file_store_files"`
	Classes         []RetentionClassSummary `json:"classes"`
	UpdateFloorSeq  int64                   `json:"update_floor_sequence"`
	UpdateMaxSeq    int64                   `json:"update_max_sequence"`
	ReconcileTasks  int64                   `json:"reconcile_required_tasks"`
	QuarantinedAuth int64                   `json:"quarantined_identities"`
}

type RetentionPruneRequest struct {
	Command
	EventsMaxAgeSeconds     int64  `json:"events_max_age_seconds,omitempty"`
	EventsMinKeep           int    `json:"events_min_keep,omitempty"`
	UpdateFeedMaxAgeSeconds int64  `json:"update_feed_max_age_seconds,omitempty"`
	UpdateFeedMinKeep       int    `json:"update_feed_min_keep,omitempty"`
	AuditMaxAgeSeconds      int64  `json:"audit_max_age_seconds,omitempty"`
	AuditMinKeep            int    `json:"audit_min_keep,omitempty"`
	MaxRowsPerClass         int    `json:"max_rows_per_class,omitempty"`
	DryRun                  bool   `json:"dry_run,omitempty"`
	Reason                  string `json:"reason"`
}

type RetentionPruneOutcome struct {
	DryRun             bool            `json:"dry_run"`
	EventsPruned       int64           `json:"events_pruned"`
	UpdateFeedPruned   int64           `json:"update_feed_pruned"`
	AuditPruned        int64           `json:"audit_pruned"`
	NewUpdateFloorSeq  int64           `json:"new_update_floor_sequence"`
	OccurrencesKept    int64           `json:"occurrences_kept"`
	RecoveryFencesKept int64           `json:"recovery_fences_kept"`
	After              RetentionReport `json:"after"`
}

type LocalRetentionReport struct {
	ObservedAt        int64 `json:"observed_at"`
	DatabaseBytes     int64 `json:"database_bytes"`
	TotalJournals     int64 `json:"total_journals"`
	PendingJournals   int64 `json:"pending_journals"`
	ProtectedJournals int64 `json:"protected_journals"`
	PrunableJournals  int64 `json:"prunable_journals"`
	OutboxItems       int64 `json:"outbox_items"`
	JournalsPruned    int64 `json:"journals_pruned,omitempty"`
	DryRun            bool  `json:"dry_run,omitempty"`
}

func (r RetentionPruneRequest) Normalize() (RetentionPruneRequest, error) {
	if err := CheckText(r.Reason, "retention prune reason", 8192, true); err != nil {
		return r, err
	}
	if r.EventsMaxAgeSeconds == 0 && r.UpdateFeedMaxAgeSeconds == 0 && r.AuditMaxAgeSeconds == 0 {
		return r, Fail(Invalid, "at least one positive max_age_seconds policy is required")
	}
	for _, age := range []int64{r.EventsMaxAgeSeconds, r.UpdateFeedMaxAgeSeconds, r.AuditMaxAgeSeconds} {
		if age != 0 && age < MinRetentionAgeSeconds {
			return r, Fail(Invalid, "retention max_age_seconds must be 0 (unchanged) or at least 3600 seconds")
		}
	}
	if r.EventsMinKeep < 0 || r.UpdateFeedMinKeep < 0 || r.AuditMinKeep < 0 {
		return r, Fail(Invalid, "retention min_keep counts cannot be negative")
	}
	out := r
	if out.MaxRowsPerClass == 0 {
		out.MaxRowsPerClass = DefaultRetentionBatch
	}
	if out.MaxRowsPerClass < 1 || out.MaxRowsPerClass > MaxRetentionBatchRows {
		return out, Fail(Invalid, "max_rows_per_class must be between 1 and 50000")
	}
	return out, nil
}
