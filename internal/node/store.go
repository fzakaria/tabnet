package node

import (
	"encoding/hex"
	"fmt"

	"tailscale.com/ipn"
)

// KeyValue is storage that holds strings under string keys, which is
// what a browser offers a page. A tab's session storage is one: it
// survives a reload of the tab and is emptied when the tab closes.
type KeyValue interface {
	// Get is the value under a key, and whether there is one.
	Get(key string) (string, bool)

	// Set puts a value under a key.
	Set(key, value string)

	// Remove takes a key away.
	Remove(key string)
}

// keyValueStore keeps a node's state in a KeyValue. The state is bytes
// and the storage holds strings, so each value is written as hex.
type keyValueStore struct {
	storage KeyValue
}

// NewStore is a store for a node's state over a browser's storage. A
// node started again over the same storage is the same node: the state
// holds the node's keys.
func NewStore(storage KeyValue) ipn.StateStore {
	return &keyValueStore{storage: storage}
}

func (s *keyValueStore) ReadState(id ipn.StateKey) ([]byte, error) {
	encoded, ok := s.storage.Get(string(id))
	if !ok {
		return nil, ipn.ErrStateNotExist
	}

	state, err := hex.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("node: stored state %q: %w", id, err)
	}
	return state, nil
}

func (s *keyValueStore) WriteState(id ipn.StateKey, state []byte) error {
	// Writing nil is how a caller removes a key.
	if state == nil {
		s.storage.Remove(string(id))
		return nil
	}

	s.storage.Set(string(id), hex.EncodeToString(state))
	return nil
}
