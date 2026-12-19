package telemetry

import (
	"strings"
	"sync"

	"github.com/jfxdev/grom/backend/internal/constants"
)

const otherLabel = "other"

// oneOf keeps label values inside a closed set; anything else becomes "other".
func oneOf(value string, allowed ...string) string {
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return otherLabel
}

func scopeAction(action string) string {
	switch action {
	case constants.RegistryActionPull, constants.RegistryActionPush, constants.RegistryActionDelete:
		return action
	case "*":
		return "all"
	default:
		return otherLabel
	}
}

// boundedVersion keeps build and migration identifiers to a short, safe
// character set so they cannot carry arbitrary data into labels.
func boundedVersion(value string) string {
	const maxLength = 64
	var builder strings.Builder
	for _, character := range value {
		if builder.Len() >= maxLength {
			break
		}
		switch {
		case character >= 'a' && character <= 'z', character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9', character == '.', character == '-', character == '_', character == '+':
			builder.WriteRune(character)
		default:
			builder.WriteRune('_')
		}
	}
	if builder.Len() == 0 {
		return "unknown"
	}
	return builder.String()
}

// projectLabels admits at most a fixed number of distinct project slugs for
// the lifetime of the process. Callers only pass slugs proven by a verified
// registry token, so the set is already bounded by the installation's
// projects; the cap is defence in depth.
type projectLabels struct {
	mu    sync.Mutex
	seen  map[string]struct{}
	limit int
}

func newProjectLabels() *projectLabels {
	return &projectLabels{seen: make(map[string]struct{}), limit: constants.MaxMetricsProjectLabels}
}

func (p *projectLabels) label(project string) string {
	if project == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.seen[project]; ok {
		return project
	}
	if len(p.seen) >= p.limit {
		return constants.MetricsOverflowProject
	}
	p.seen[project] = struct{}{}
	return project
}
