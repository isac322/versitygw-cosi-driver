package state

import (
	"context"
	"fmt"
	"strconv"
	"sync"
)

// MemoryStore isolates records from caller mutations and supports version checks.
type MemoryStore struct {
	mu      sync.Mutex
	records map[string]*GrantRecord
	version uint64
}

// Get returns a copy of the stored record.
func (s *MemoryStore) Get(ctx context.Context, accountID string) (*GrantRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("get grant record: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if record := s.records[accountID]; record != nil {
		return clone(record), nil
	}
	return nil, ErrNotFound
}

// Create stores the record if the account does not already have one.
func (s *MemoryStore) Create(ctx context.Context, record *GrantRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("create grant record: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records[record.AccountID] != nil {
		return ErrAlreadyExists
	}
	if s.records == nil {
		s.records = make(map[string]*GrantRecord)
	}
	s.save(record)
	return nil
}

// Update replaces the record if its version matches.
func (s *MemoryStore) Update(ctx context.Context, record *GrantRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("update grant record: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.records[record.AccountID]
	if old == nil {
		return ErrNotFound
	}
	if old.ResourceVersion != record.ResourceVersion {
		return ErrConflict
	}
	s.save(record)
	return nil
}

// Delete removes the record if it exists.
func (s *MemoryStore) Delete(ctx context.Context, accountID string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete grant record: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, accountID)
	return nil
}

func (s *MemoryStore) save(record *GrantRecord) {
	s.version++
	record.ResourceVersion = strconv.FormatUint(s.version, 10)
	s.records[record.AccountID] = clone(record)
}
