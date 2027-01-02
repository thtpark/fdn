package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/releasepolicy"
)

func TestReleasePolicyFaultEvents(t *testing.T) {
	required := map[testID]string{{"example/store", "TestLostReply"}: "store/request_test.go"}
	const start = `{"Package":"example/store","Test":"TestLostReply","Action":"run"}` + "\n"
	const pass = `{"Package":"example/store","Test":"TestLostReply","Action":"pass"}` + "\n"
	const done = `{"Package":"example/store","Action":"pass"}` + "\n"
	const skip = `{"Package":"example/store","Test":"TestLostReply/window","Action":"skip"}` + "\n"
	for _, data := range []string{
		"", "invalid", start, pass + done, start + pass, start + start + pass + done, start + pass + pass + done,
		start + skip + pass + done, strings.ReplaceAll(start+pass+done, "example/store", "example/other"),
		strings.ReplaceAll(start+pass+done, "TestLostReply", "TestLostReply/check"),
		start + strings.Replace(pass, "pass", "skip", 1), start + pass + done + `{"Action":"fail","Package":"example/other"}`,
	} {
		if err := checkTestEvents(strings.NewReader(data), io.Discard, required); err == nil {
			t.Fatalf("accepted incomplete or inconsistent events %s", data)
		}
	}
	var output bytes.Buffer
	if err := checkTestEvents(strings.NewReader(start+pass+done), &output, required); err != nil || !strings.Contains(output.String(), "Verified 1") {
		t.Fatal(err, output.String())
	}
	const log = `{"Package":"example/store","Test":"TestLostReply","Action":"output","Output":"receipt lost"}` + "\n"
	output.Reset()
	if err := checkTestEvents(strings.NewReader(start+log+strings.Replace(pass, "pass", "fail", 1)), &output, required); err == nil || !strings.Contains(output.String(), "receipt lost") {
		t.Fatal("missing failed test output")
	}
}

func TestReleasePolicyFaultDeclarations(t *testing.T) {
	test := releasepolicy.FailureTest{Case: "TestLostReply", Source: "store/request_test.go"}
	a := &releasepolicy.ReliabilityAssessment{Changes: []releasepolicy.ReliabilityChange{{ID: "store", FailureTests: []releasepolicy.FailureTest{test}}}}
	source := "package store\n// TestLostReply"
	read := func(name string, limit int64) ([]byte, error) { return []byte(source), nil }
	if _, err := requiredTests(read, a); err == nil {
		t.Fatal("comment counted as a test")
	}
	source = "package store\nfunc TestLostReply(t *testing.T) {}"
	if got, err := requiredTests(read, a); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}
