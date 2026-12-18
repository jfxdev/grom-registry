package application

import (
	"errors"
	"sync"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

var ErrRepositoryPolicyBusy = errors.New("a lifecycle run or policy update is in progress; retry after it finishes")

// repositoryPolicyGate fences lifecycle execution and policy commits inside
// Grom's single active process. Policy writers can run concurrently with
// each other because the store still checks their expected versions.
type repositoryPolicyGate struct {
	mu     sync.Mutex
	active map[foundation.ID]repositoryPolicyActivity
}

type repositoryPolicyActivity struct {
	writers   int
	lifecycle bool
}

func (g *repositoryPolicyGate) acquire(repository foundation.ID, lifecycle bool) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	activity := g.active[repository]
	if activity.lifecycle || (lifecycle && activity.writers != 0) {
		return nil, ErrRepositoryPolicyBusy
	}
	if g.active == nil {
		g.active = make(map[foundation.ID]repositoryPolicyActivity)
	}
	if lifecycle {
		activity.lifecycle = true
	} else {
		activity.writers++
	}
	g.active[repository] = activity
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		activity := g.active[repository]
		if lifecycle || activity.writers == 1 {
			delete(g.active, repository)
		} else {
			activity.writers--
			g.active[repository] = activity
		}
	}, nil
}
