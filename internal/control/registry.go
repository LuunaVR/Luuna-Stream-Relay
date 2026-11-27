package control

import (
	"errors"
	"sync"
)

// Registry is the set of channels, which can grow while the relay runs (a channel is
// made for each person an admin approves). It is safe to use from many goroutines.
type Registry struct {
	mu       sync.RWMutex
	m        map[string]ChannelEntry
	disabled map[string]bool
}

// NewRegistry starts a registry with the given channels.
func NewRegistry(channels map[string]ChannelEntry) *Registry {
	r := &Registry{m: map[string]ChannelEntry{}, disabled: map[string]bool{}}
	for id, e := range channels {
		r.m[id] = e
	}
	return r
}

// Get returns a channel (even one that is switched off, for the admin view).
func (r *Registry) Get(id string) (ChannelEntry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.m[id]
	return e, ok
}

// Active returns a channel that is not switched off: what OBS may publish to.
func (r *Registry) Active(id string) (ChannelEntry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.m[id]
	return e, ok && !r.disabled[id]
}

// Enabled reports whether a channel exists and is not switched off.
func (r *Registry) Enabled(id string) bool {
	_, ok := r.Active(id)
	return ok
}

// Add puts a new channel in.
func (r *Registry) Add(id string, e ChannelEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.m[id]; ok {
		return errors.New("control: that channel already exists")
	}
	r.m[id] = e
	return nil
}

// SetDisabled switches a channel off (its owner and OBS can no longer reach it) or on.
func (r *Registry) SetDisabled(id string, off bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if off {
		r.disabled[id] = true
	} else {
		delete(r.disabled, id)
	}
}

// All returns a copy of every channel.
func (r *Registry) All() map[string]ChannelEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]ChannelEntry, len(r.m))
	for id, e := range r.m {
		out[id] = e
	}
	return out
}

// Len is how many channels there are.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.m)
}
