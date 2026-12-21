package dash

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// 问题清单 #48：同一后端既是 backends.json 旧卡、又是 relay members 合成
// 的 server 卡时，旧卡已被 suppressed（不再展示），但两条探活路径都会发
// /v1/health —— 每 5 秒一轮就是每后端约 23 次/分，正好是该问题的分布。
// 本轮旧后端真探过的结果应被 server 卡复用，同一轮只打一次。
func TestServerCardReusesLegacyProbe(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true,"name":"kaggle-2"}`))
	}))
	defer srv.Close()

	rt := loadRouter(t, `{"name":"kaggle-2","url":"`+srv.URL+`","priority":20}`)
	c := &Collector{cfg: Config{}, rt: rt}
	relay := &RelayState{Reported: true, Groups: []RelayGroup{{Members: []string{"kaggle-2"}}}}

	// 本轮旧后端已经真探过：卡片只复用，不再发请求。
	legacy := map[string]client.Health{"kaggle-2": {OK: true, Name: "kaggle-2"}}
	cards, _ := c.collectServerCards(context.Background(), relay, nil, legacy)
	if n := hits.Load(); n != 0 {
		t.Fatalf("旧后端本轮已探过，卡片不应重复探活，实际请求 %d 次", n)
	}
	if len(cards) != 1 || !cards[0].Fresh || !cards[0].OK {
		t.Fatalf("卡片应复用探活结果并标 Fresh：%+v", cards)
	}

	// 本轮没真探（未到点/无 legacy 结果）时保持原语义：卡片自己探一次。
	c.beginCardRound()
	cards, _ = c.collectServerCards(context.Background(), relay, nil, nil)
	if n := hits.Load(); n != 1 {
		t.Fatalf("无 legacy 结果时卡片应自己探 1 次，实际 %d 次", n)
	}
	if len(cards) != 1 || !cards[0].OK {
		t.Fatalf("卡片探活应成功：%+v", cards)
	}
}

// 同一轮内同名同 URL 的重复目标只探一次（relay/executors 登记重复时）。
func TestProbeHealthTargetsDedupesSameTarget(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true,"name":"kaggle-2"}`))
	}))
	defer srv.Close()

	targets := []healthTarget{
		{name: "kaggle-2", url: srv.URL},
		{name: "kaggle-2", url: srv.URL},
		{name: "kaggle-1", url: srv.URL},
	}
	health := probeHealthTargets(context.Background(), targets, time.Second)
	if n := hits.Load(); n != 2 {
		t.Fatalf("同名同 URL 只应探 1 次，want 2 次请求（kaggle-2/kaggle-1），实际 %d", n)
	}
	if len(health) != 2 {
		t.Fatalf("两个 backend 都应有结果，实际 %d", len(health))
	}
}
