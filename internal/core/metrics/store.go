package metrics

import (
	"sync"
	"time"
)

// DefaultCapacity keeps one hour at a 15 second interval.
const DefaultCapacity = 240

// Store keeps the recent snapshots of each cluster in memory, oldest
// first. History lasts only as long as the process: a query backend is
// what keeps it across restarts.
type Store struct {
	// Capacity is the number of snapshots kept per cluster; 0 means
	// DefaultCapacity.
	Capacity int

	mu   sync.RWMutex
	data map[string][]*Snapshot
}

// Key identifies a cluster in the store.
func Key(namespace, name string) string { return namespace + "/" + name }

// Add appends a snapshot, dropping the oldest past capacity.
func (s *Store) Add(snap *Snapshot) {
	limit := s.Capacity
	if limit <= 0 {
		limit = DefaultCapacity
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string][]*Snapshot{}
	}
	key := Key(snap.Namespace, snap.Cluster)
	list := append(s.data[key], snap)
	if len(list) > limit {
		list = append([]*Snapshot(nil), list[len(list)-limit:]...)
	}
	s.data[key] = list
}

// Latest is the newest snapshot of a cluster, or nil.
func (s *Store) Latest(key string) *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.data[key]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

// Before is the newest snapshot taken at or before t, or nil.
func (s *Store) Before(key string, t time.Time) *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.data[key]
	for i := len(list) - 1; i >= 0; i-- {
		if !list[i].At.After(t) {
			return list[i]
		}
	}
	return nil
}

// Since returns the snapshots taken after t, oldest first.
func (s *Store) Since(key string, t time.Time) []*Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.data[key]
	i := len(list)
	for i > 0 && list[i-1].At.After(t) {
		i--
	}
	return append([]*Snapshot(nil), list[i:]...)
}

// Point is one value at one time.
type Point struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// Series returns a signal's cluster-wide values since t, skipping
// snapshots where it was unknown.
func (s *Store) Series(key string, sig Signal, t time.Time) []Point {
	var out []Point
	for _, snap := range s.Since(key, t) {
		if v, ok := snap.Values[sig]; ok {
			out = append(out, Point{At: snap.At, Value: v})
		}
	}
	return out
}
