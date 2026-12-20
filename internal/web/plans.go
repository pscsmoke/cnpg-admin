package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// PlanTTL is how long a checked plan can be applied. After that the person
// plans again, so they never apply a change checked against stale state.
const PlanTTL = 10 * time.Minute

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
	p.view.ID = hex.EncodeToString(b)
	p.view.ExpiresAt = now.Add(PlanTTL)
	s.plans[p.view.ID] = p
	return p.view, nil
}

// take removes and returns a live plan, so a plan applies at most once even
// if the button is pressed twice.
func (s *planStore) take(id string) (*pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, false
	}
	delete(s.plans, id)
	if s.now().After(p.view.ExpiresAt) {
		return nil, false
	}
	return p, true
}

// peek returns a live plan without removing it.
func (s *planStore) peek(id string) (*pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || s.now().After(p.view.ExpiresAt) {
		return nil, false
	}
	return p, true
}

func (s *planStore) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.plans, id)
}
