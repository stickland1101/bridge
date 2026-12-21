package deployorder

// MockBackend is the deterministic single-lease synthetic acceptance mock used
// by the CLI for replayable acceptance runs. Tests may use it or their own.
type MockBackend struct {
	Current  Runtime
	Verdicts map[string]Verdict
	Ops      []string
}

func NewMockBackend(pre, post Verdict) *MockBackend {
	return &MockBackend{
		Current: Runtime{
			Image:       "bridge:old",
			AcpRemote:   "acp-remote:old",
			LeaseVolume: "lease-vol:old",
			ConfigHash:  "cfg-old",
			Relay: RelaySpec{
				User:                  RequiredRelayUser,
				EnvFile:               RequiredRelayEnvFile,
				McpRelayOverrideMount: RequiredMcpRelayOverrideMount,
			},
		},
		Verdicts: map[string]Verdict{"pre": pre, "post": post},
	}
}

func (m *MockBackend) Snapshot() Runtime { return m.Current }

func (m *MockBackend) StageLeaseVolume(man *Manifest) error {
	m.Ops = append(m.Ops, "stage_lease_volume")
	m.Current.LeaseVolume = man.ReleaseID + ":lease-staged"
	return nil
}

func (m *MockBackend) AcceptLease(phase string) Verdict {
	m.Ops = append(m.Ops, "accept:"+phase)
	return m.Verdicts[phase]
}

func (m *MockBackend) ReplaceContainerAndAcpRemote(man *Manifest) error {
	m.Ops = append(m.Ops, "replace_container_and_acp_remote")
	m.Current.Image = man.Components.BridgeImage.Tag + "@" + man.Components.BridgeImage.SHA256
	m.Current.AcpRemote = man.Components.AcpRemote.Version + "@" + man.Components.AcpRemote.SHA256
	m.Current.ConfigHash = "cfg-" + man.ReleaseID
	return nil
}

func (m *MockBackend) RollbackAll(previous Runtime, man *Manifest) error {
	m.Ops = append(m.Ops, "rollback_all")
	m.Current = previous
	return nil
}
