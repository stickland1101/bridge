package main

// Deployment-form guard for the dash DB-read cutover/rollback switches.
//
// compose already injects BRIDGE_DASH_DB_READ_ENABLE/DISABLED, but the other
// production entrypoints (run-control-docker, the host systemd unit, and the
// cron keepalive) did not. A host using one of those forms would silently keep
// the cutover at its default OFF even after an operator armed it, or would not
// be able to roll back with DISABLED=1. This test pins all forms to the same
// default-0 passthrough, with dash.env allowed to override the systemd values.

import (
	"strings"
	"testing"
)

func TestDashDeployWiresDBReadCutoverSwitch(t *testing.T) {
	compose := string(mustReadFile(t, dashControlCompose))
	dashBlock := composeServiceBlock(t, compose, "dash")
	for _, want := range []string{
		`BRIDGE_DASH_DB_READ_ENABLE: "${BRIDGE_DASH_DB_READ_ENABLE:-0}"`,
		`BRIDGE_DASH_DB_READ_DISABLED: "${BRIDGE_DASH_DB_READ_DISABLED:-0}"`,
	} {
		if !strings.Contains(dashBlock, want) {
			t.Errorf("compose dash service missing %q", want)
		}
	}

	spec := string(mustReadFile(t, "../../deploy/docker/containers.spec.json"))
	for _, want := range []string{"BRIDGE_DASH_DB_READ_ENABLE", "BRIDGE_DASH_DB_READ_DISABLED"} {
		if !strings.Contains(spec, want) {
			t.Errorf("containers.spec.json missing generated dash env key %s", want)
		}
	}

	dockerSh := string(mustReadFile(t, "../../deploy/docker/run-control-docker.sh"))
	for _, want := range []string{
		`-e BRIDGE_DASH_DB_READ_ENABLE="${BRIDGE_DASH_DB_READ_ENABLE:-0}"`,
		`-e BRIDGE_DASH_DB_READ_DISABLED="${BRIDGE_DASH_DB_READ_DISABLED:-0}"`,
	} {
		if !strings.Contains(dockerSh, want) {
			t.Errorf("run-control-docker.sh dash container missing %q", want)
		}
	}

	systemd := string(mustReadFile(t, "../../deploy/systemd/bridge-dash.service"))
	fileAt := strings.Index(systemd, "EnvironmentFile=-%h/.config/bridge/dash.env")
	for _, want := range []string{
		"Environment=BRIDGE_DASH_DB_READ_ENABLE=0",
		"Environment=BRIDGE_DASH_DB_READ_DISABLED=0",
	} {
		at := strings.Index(systemd, want)
		if at < 0 || fileAt < 0 || at > fileAt {
			t.Errorf("bridge-dash.service must default %q before dash.env override (envAt=%d fileAt=%d)", want, at, fileAt)
		}
	}

	keepalive := string(mustReadFile(t, "../../deploy/dash-keepalive.sh"))
	for _, want := range []string{
		`export BRIDGE_DASH_DB_READ_ENABLE="${BRIDGE_DASH_DB_READ_ENABLE:-0}"`,
		`export BRIDGE_DASH_DB_READ_DISABLED="${BRIDGE_DASH_DB_READ_DISABLED:-0}"`,
	} {
		if !strings.Contains(keepalive, want) {
			t.Errorf("dash-keepalive.sh missing %q", want)
		}
	}

	envExample := string(mustReadFile(t, "../../deploy/docker/control.env.example"))
	for _, want := range []string{"BRIDGE_DASH_DB_READ_ENABLE", "BRIDGE_DASH_DB_READ_DISABLED"} {
		if !strings.Contains(envExample, want) {
			t.Errorf("control.env.example missing documented %s", want)
		}
	}
}
