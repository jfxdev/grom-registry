package application

import (
	"errors"
	"testing"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

func TestRepositoryPolicyGateFencesLifecycleFromPolicyWriters(t *testing.T) {
	var gate repositoryPolicyGate
	repository, other := foundation.NewID(), foundation.NewID()
	acquire := func(id foundation.ID, lifecycle bool) func() {
		t.Helper()
		release, err := gate.acquire(id, lifecycle)
		if err != nil {
			t.Fatalf("acquire(lifecycle=%v): %v", lifecycle, err)
		}
		return release
	}
	busy := func(id foundation.ID, lifecycle bool) {
		t.Helper()
		if _, err := gate.acquire(id, lifecycle); !errors.Is(err, ErrRepositoryPolicyBusy) {
			t.Fatalf("acquire(lifecycle=%v) = %v, want busy", lifecycle, err)
		}
	}

	firstWriter, secondWriter := acquire(repository, false), acquire(repository, false)
	busy(repository, true)
	releaseOther := acquire(other, true)
	firstWriter()
	busy(repository, true)
	secondWriter()
	run := acquire(repository, true)
	busy(repository, false)
	busy(repository, true)
	run()
	releaseOther()
	acquire(repository, false)()
	if len(gate.active) != 0 {
		t.Fatalf("released gate kept state: %#v", gate.active)
	}
}
