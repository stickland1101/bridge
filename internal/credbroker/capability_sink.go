package credbroker

// CapabilitySink receives public capability metadata snapshots for the unified
// cred_capabilities current-state table. It never receives the token or its
// hash: the snapshot is a cloned Capability and the adapter must drop
// TokenSHA256.
type CapabilitySink interface {
	WriteCapability(Capability) error
}

// SetCapabilitySink attaches the unified current-state writer.
func (s *Store) SetCapabilitySink(sink CapabilitySink) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.capSink = sink
	s.mu.Unlock()
}

// SyncCapabilities pushes every currently loaded capability into the sink.
// Called at broker startup so pre-existing capabilities.json metadata becomes
// queryable in bridge.db even before the next mutation.
func (s *Store) SyncCapabilities() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	sink := s.capSink
	caps := make([]*Capability, 0, len(s.caps))
	for _, c := range s.caps {
		caps = append(caps, c.Clone())
	}
	s.mu.Unlock()
	if sink == nil {
		return nil
	}
	for _, c := range caps {
		if c == nil {
			continue
		}
		if err := sink.WriteCapability(*c); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) notifyCapabilityLocked(c *Capability) {
	if s.capSink == nil || c == nil {
		return
	}
	// Sink failures (DB unavailable) are handled inside the sink via its local
	// spool; capability state itself must not fail because the mirror is down.
	_ = s.capSink.WriteCapability(*c.Clone())
}
