package node

import (
	"errors"
	"testing"

	"tailscale.com/ipn"
)

// mapStorage is a KeyValue held in a map, standing in for a browser's
// session storage.
type mapStorage map[string]string

func (m mapStorage) Get(key string) (string, bool) {
	value, ok := m[key]
	return value, ok
}

func (m mapStorage) Set(key, value string) { m[key] = value }

func (m mapStorage) Remove(key string) { delete(m, key) }

// TestStore checks the store that keeps a node's state in a browser's
// key-value storage, over a map. Bytes written under a key have to come
// back unchanged, bytes that are not text among them, since the storage
// holds strings only. A key never written has to be reported as not
// existing, which is how a node tells a first start from a later one,
// and writing nil has to remove a key.
func TestStore(t *testing.T) {
	storage := mapStorage{}
	store := NewStore(storage)

	const key = ipn.StateKey("profile-1")
	written := []byte{0x00, 0xff, '{', '"', 0x80}

	if _, err := store.ReadState(key); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("reading a key never written: %v, want ErrStateNotExist", err)
	}

	if err := store.WriteState(key, written); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	read, err := store.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if string(read) != string(written) {
		t.Errorf("read %v, want %v", read, written)
	}

	if err := store.WriteState(key, nil); err != nil {
		t.Fatalf("WriteState(nil): %v", err)
	}
	if _, err := store.ReadState(key); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Errorf("reading a removed key: %v, want ErrStateNotExist", err)
	}
	if len(storage) != 0 {
		t.Errorf("a removed key left %d entries in the storage", len(storage))
	}

	// What the storage holds is damaged or was written by something else.
	storage.Set(string(key), "not hex")
	if _, err := store.ReadState(key); err == nil {
		t.Error("reading a value that is not the store's own succeeded")
	}
}
