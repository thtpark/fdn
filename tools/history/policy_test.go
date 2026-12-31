package main

import (
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/releasepolicy"
	"testing"
)

func TestReleasePolicyRetirementEvidence(t *testing.T) {
	record := releasepolicy.Record{Version: "0.3.99", Compatibility: "deprecating"}
	next := map[string]string{"0.3.99": ""}
	if err := checkNotices(record, next); err == nil {
		t.Fatal("unannounced retirement")
	}
	record.Migrations = []string{evolution.RichReport + ".v1 moves to " + evolution.Settlement + ".v1"}
	if err := checkNotices(record, next); err != nil {
		t.Fatal(err)
	}
	record.Version = "0.4.0"
	next["0.3.99"] = record.Version
	if err := checkNotices(record, next); err == nil {
		t.Fatal("retirement classified as a warning")
	}
	record.Compatibility = "breaking"
	if err := checkNotices(record, next); err != nil {
		t.Fatal(err)
	}
}
