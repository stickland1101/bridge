package server

import (
	"reflect"
	"testing"
)

func TestSessionEnvFromQueryAllowlistAndSecretReject(t *testing.T) {
	s := &Server{cfg: Config{EnvPassthrough: []string{"COLAB_VAR"}}}
	q := map[string][]string{"env": {
		"NODE_OPTIONS=--max-old-space-size=4096\nUV_THREADPOOL_SIZE=8",
		"BRIDGE_TRACE=1\nCOLAB_VAR=ok\nBRIDGE_TOKEN=leak\nAWS_SECRET_ACCESS_KEY=leak\nUNKNOWN=no\nBRIDGE_ENV_PASSTHROUGH=COLAB_VAR",
	}}
	got := s.sessionEnvFromQuery(q)
	want := map[string]string{
		"NODE_OPTIONS": "--max-old-space-size=4096", "UV_THREADPOOL_SIZE": "8",
		"BRIDGE_TRACE": "1", "COLAB_VAR": "ok", "BRIDGE_ENV_PASSTHROUGH": "COLAB_VAR",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v want %#v", got, want)
	}
}
