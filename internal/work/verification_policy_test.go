package work

import (
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestVerificationPolicyPreparationKey(t *testing.T) {
	task := domain.Task{Title: "Daily progress"}
	standard := contentHash(task)
	task.SkipVerification = new(false)
	if contentHash(task) != standard {
		t.Fatal("explicit verification should preserve the ordinary preparation key")
	}
	task.SkipVerification = new(true)
	if contentHash(task) == standard {
		t.Fatal("changing verification must invalidate the preparation key")
	}
	task.SkipVerification, task.Repetitive = nil, true
	legacy := contentHash(task)
	task.SkipVerification = new(false)
	if contentHash(task) == legacy {
		t.Fatal("a template opting into verification reused its default preparation")
	}
}
