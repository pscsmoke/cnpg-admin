package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// PlanTTL is how long a checked plan can be applied. After that the person
// plans again, so they never apply a change checked against stale state.
const PlanTTL = 10 * time.Minute

// maxPlansPerOwner bounds the plans one person can have waiting. Each holds
// the objects it would write, so without a bound one signed-in person could
// fill the server's memory by planning in a loop. Past it, their oldest
// plan is dropped; a person works on one or two at a time.
const maxPlansPerOwner = 20

// stepView is one API call of a plan.
type stepView struct {
	Verb      string `json:"verb"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Why       string `json:"why"`
}

// planView is a checked change as the browser sees it.
type planView struct {
	ID      string          `json:"id"`
	Context string          `json:"context"`
	Kind    string          `json:"kind"`
	Title   string          `json:"title"`
	Details []change.Detail `json:"details"`
	// Diff lists each field the change edits, before and after.
	Diff        []change.FieldChange `json:"diff,omitempty"`
	Steps       []stepView           `json:"steps"`
	Warnings    []string             `json:"warnings"`
	Destructive bool                 `json:"destructive"`
	// Confirm, when set, must be typed back to apply.
	Confirm   string    `json:"confirm,omitempty"`
	Manifest  string    `json:"manifest,omitempty"` // YAML
	ExpiresAt time.Time `json:"expiresAt"`
	// Done says what happens after applying, such as where to watch it.
	Done string `json:"done"`
}

// pending is a plan the API server accepted in a dry run, kept until it is
// applied, cancelled or expires. Applying runs exactly what was checked.
type pending struct {
	view  planView
	apply func(ctx context.Context) error
	// entry and clients are what the audit log records.
	entry   audit.Entry
	clients *kube.Clients
	// owner is who planned it (see owner); others cannot see or apply it.
	owner string
}

// owner keys plans to the person who made them: the user and groups they
// act as, so a plan never runs with someone else's rights.
func owner(r *http.Request) string {
	id := identityOf(r)
	if id == nil {
		return ""
	}
	return id.Source + "\x00" + id.User + "\x00" + strings.Join(id.Groups, "\x00")
}

type planStore struct {
	mu    sync.Mutex
	plans map[string]*pending
	now   func() time.Time
}

func newPlanStore(now func() time.Time) *planStore {
	return &planStore{plans: map[string]*pending{}, now: now}
}

func (s *planStore) put(p *pending) (planView, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return planView{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, old := range s.plans {
		if now.After(old.view.ExpiresAt) {
			delete(s.plans, id)
		}
	}
	mine, oldest := 0, ""
	for id, old := range s.plans {
		if old.owner != p.owner {
			continue
		}
		mine++
		if oldest == "" || old.view.ExpiresAt.Before(s.plans[oldest].view.ExpiresAt) {
			oldest = id
		}
	}
	if mine >= maxPlansPerOwner {
		delete(s.plans, oldest)
	}
	p.view.ID = hex.EncodeToString(b)
	p.view.ExpiresAt = now.Add(PlanTTL)
	s.plans[p.view.ID] = p
	return p.view, nil
}

// take removes and returns a live plan, so a plan applies at most once even
// if the button is pressed twice.
func (s *planStore) take(id, owner string) (*pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.owner != owner {
		return nil, false
	}
	delete(s.plans, id)
	if s.now().After(p.view.ExpiresAt) {
		return nil, false
	}
	return p, true
}

// peek returns a live plan without removing it.
func (s *planStore) peek(id, owner string) (*pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.owner != owner || s.now().After(p.view.ExpiresAt) {
		return nil, false
	}
	return p, true
}

func (s *planStore) drop(id, owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.plans[id]; ok && p.owner == owner {
		delete(s.plans, id)
	}
}
