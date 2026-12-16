package state

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryStoreVersionAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := new(MemoryStore)
	const accountID = "ba-memory-test"
	_, err := store.Get(ctx, accountID)
	require.ErrorIs(t, err, ErrNotFound)
	record := &GrantRecord{AccountID: accountID, Buckets: []Bucket{{BucketID: "original"}}, Parameters: map[string]string{"objectPrefix": "original/"}}
	require.NoError(t, store.Create(ctx, record))
	require.ErrorIs(t, store.Create(ctx, &GrantRecord{AccountID: accountID}), ErrAlreadyExists)
	record.Buckets[0].BucketID = "mutated"
	record.Parameters["objectPrefix"] = "mutated/"
	saved, err := store.Get(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, "original", saved.Buckets[0].BucketID)
	require.Equal(t, "original/", saved.Parameters["objectPrefix"])
	saved.AccessKeyID = "new-key"
	require.NoError(t, store.Update(ctx, saved))
	require.ErrorIs(t, store.Update(ctx, record), ErrConflict)
	current, err := store.Get(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, "new-key", current.AccessKeyID)
	require.NoError(t, store.Delete(ctx, accountID))
	require.NoError(t, store.Delete(ctx, accountID))
	_, err = store.Get(ctx, accountID)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, store.Create(ctx, saved))
	require.ErrorIs(t, store.Update(ctx, current), ErrConflict, "recreation must not allow a stale update")
}
