package message

import (
	"bytes"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestFieldLimitsProjectNestedResultsWithoutChangingSource(t *testing.T) {
	limits := FieldLimits{"Go_Task": 49}
	task := domain.Task{
		ID: "task", OccurrencePeriodKey: "daily", SkipVerification: new(false),
		ManagementKey: "key", ManagementSubject: "subject",
		Coordination: &domain.TaskCoordination{OwnerID: "owner"}, PendingDependencies: []string{"dependency"},
		CoordinationSince: 1, EscalatedAt: 2, DependencyRevision: 3,
	}
	original := domain.Page[domain.Task]{Items: []domain.Task{task, task}, NextCursor: "next"}
	before := mustPayload(t, original)
	projected, err := limits.MarshalPayload(original)
	if err != nil {
		t.Fatal(err)
	}
	old := domain.Task{ID: "task", OccurrencePeriodKey: "daily"}
	if !bytes.Equal(projected, mustPayload(t, domain.Page[domain.Task]{Items: []domain.Task{old, old}, NextCursor: "next"})) {
		t.Fatal("projection changed a supported field or emitted an extension field")
	}
	if !bytes.Equal(before, mustPayload(t, original)) {
		t.Fatal("projection mutated the shared task page")
	}
	var page domain.Page[domain.Task]
	if err := limits.UnmarshalPayload(projected, &page); err != nil {
		t.Fatal(err)
	}
	requireCode(t, limits.UnmarshalPayload(before, &page), domain.Invalid)
	if page.Items[0].Coordination != nil || page.Items[0].SkipVerification != nil {
		t.Fatal("failed decode mutated destination")
	}
}

func TestFieldLimitsRejectExplicitFalseInNestedBinding(t *testing.T) {
	// Field 27 in TaskChange contains a Catalog binding. Explicitly send
	// binding field 3 with value false, omitted by the current encoder.
	binding := protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), []byte{8, 0})
	data := protowire.AppendBytes(protowire.AppendTag(nil, 27, protowire.BytesType), binding)
	var change domain.TaskChange
	if err := UnmarshalPayload(data, &change); err != nil || change.Catalog == nil || change.Catalog.AllowUnverifiedCodex {
		t.Fatal(change, err)
	}
	limits := FieldLimits{"Go_ProviderCatalogBinding": 2}
	requireCode(t, limits.UnmarshalPayload(data, &change), domain.Invalid)
	// A larger limit must never let unregistered fields through.
	limits["Go_ProviderCatalogBinding"] = 4
	binding = protowire.AppendBytes(protowire.AppendTag(nil, 4, protowire.BytesType), []byte{8, 0})
	data = protowire.AppendBytes(protowire.AppendTag(nil, 27, protowire.BytesType), binding)
	requireCode(t, limits.UnmarshalPayload(data, &change), domain.Invalid)
}
