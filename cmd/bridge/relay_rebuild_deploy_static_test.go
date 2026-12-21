package main

import (
	"os"
	"strings"
	"testing"
)

const (
	relayEntrypointPath   = "../../deploy/docker/entrypoint-relay.sh"
	relayHealthcheckPath  = "../../deploy/docker/healthcheck-relay.sh"
	relayComposePath      = "../../deploy/docker/compose.relay.yml"
	relayDockerfilePath   = "../../deploy/docker/Dockerfile"
	relayControlCompose   = "../../deploy/docker/compose.control.yml"
	relayControlComposeSh = "../../deploy/docker/run-control-compose.sh"
	relayControlDockerSh  = "../../deploy/docker/run-control-docker.sh"
)

func readRelayDeployFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func relayComposeBlock(t *testing.T, src, name string) string {
	t.Helper()
	lines := strings.Split(src, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+name+":" {
			start = i
			continue
		}
		if start >= 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") &&
			strings.HasSuffix(line, ":") {
			return strings.Join(lines[start:i], "\n")
		}
	}
	if start < 0 {
		t.Fatalf("compose service %q not found", name)
	}
	return strings.Join(lines[start:], "\n")
}

func TestRelayDeployPinsUserAndEnvFile(t *testing.T) {
	relayCompose := string(readRelayDeployFile(t, relayComposePath))
	block := relayComposeBlock(t, relayCompose, "relay")
	for _, want := range []string{
		`user: "1000:1000"`,
		"env_file:",
		"- relay.env",
		"HOME: /home/bridge",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("compose.relay.yml relay service missing %q", want)
		}
	}

	controlCompose := string(readRelayDeployFile(t, relayControlCompose))
	controlRelay := relayComposeBlock(t, controlCompose, "relay")
	for _, want := range []string{
		"\n    user: \"1000:1000\"\n",
		"\n    env_file:\n      - /home/collin/.config/bridge/relay.env\n",
		"\n      RELAY_POLICY_DIR: /home/bridge/.config/bridge/executors\n",
		"executor relay -all",
		"-dir /home/bridge/.config/bridge/executors",
	} {
		if !strings.Contains(controlRelay, want) {
			t.Errorf("compose.control.yml relay service missing %q", want)
		}
	}

	controlComposeSh := string(readRelayDeployFile(t, relayControlComposeSh))
	for _, want := range []string{
		"deploy/docker/control.env",
		"--env-file",
		"deploy/docker/compose.control.yml",
	} {
		if !strings.Contains(controlComposeSh, want) {
			t.Errorf("run-control-compose.sh missing %q (compose env-file must be persisted)", want)
		}
	}

	controlDockerSh := string(readRelayDeployFile(t, relayControlDockerSh))
	_, relayRun, ok := strings.Cut(controlDockerSh, "docker run -d --name bridge-relay ")
	relayRun, _, terminated := strings.Cut(relayRun, "\nlog ")
	if !ok || !terminated || !strings.Contains(relayRun, "--user 1000:1000") ||
		!strings.Contains(relayRun, `--env-file "$RELAY_ENV_FILE"`) ||
		!strings.Contains(relayRun, "executor relay -all") {
		t.Error("relay docker run must pin --user 1000:1000, relay --env-file and executor relay -all")
	}
	for path, script := range map[string]string{
		relayControlComposeSh: controlComposeSh,
		relayControlDockerSh:  controlDockerSh,
	} {
		beforeStop, _, ok := strings.Cut(script, "systemctl stop bridge-relay")
		if !ok || !strings.Contains(beforeStop, "\nRELAY_ENV_FILE=/home/collin/.config/bridge/relay.env\n") ||
			!strings.Contains(beforeStop, `[ ! -r "$RELAY_ENV_FILE" ]`) {
			t.Errorf("%s must check canonical relay.env before stopping the old relay", path)
		}
	}

	dockerfile := string(readRelayDeployFile(t, relayDockerfilePath))
	relayStage := relayDockerStage(t, dockerfile)
	for _, want := range []string{
		"USER 1000:1000",
		"ENV HOME=/home/bridge",
		"adduser -D -u 1000",
		"chown -R collin:collin /home/bridge",
	} {
		if !strings.Contains(relayStage, want) {
			t.Errorf("Dockerfile relay stage missing %q (image default would regress to uid 10001)", want)
		}
	}
}

func relayDockerStage(t *testing.T, dockerfile string) string {
	t.Helper()
	start := strings.Index(dockerfile, "FROM alpine:3.22 AS relay")
	if start < 0 {
		t.Fatal("Dockerfile relay stage not found")
	}
	stage, _, _ := strings.Cut(dockerfile[start:], "\nFROM ")
	return stage
}
