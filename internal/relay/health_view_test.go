package relay

import (
	"testing"
	"time"
)

// 一次 relay 503 只落到点名的后端：不全红。
func TestRelay503OnlyAffectsNamedBackend(t *testing.T) {
	now := time.Now()
	var st HealthViewStore
	for _, name := range []string{"colab-a", "colab-b", "colab-c"} {
		if !st.Observe(HealthViewFromBackendStatus(BackendStatus{Name: name, Listen: true}, 1, now)) {
			t.Fatalf("%s 初始观察应落地", name)
		}
	}
	if !st.Observe(HealthViewFrom503("colab-a", 2, now)) {
		t.Fatal("503 观察应落地")
	}
	a, _ := st.Get("colab-a")
	if a.OK || a.StatusCode != 503 {
		t.Fatalf("colab-a 应记为 503 失效: %+v", a)
	}
	for _, name := range []string{"colab-b", "colab-c"} {
		v, ok := st.Get(name)
		if !ok || !v.OK || v.StatusCode != 0 {
			t.Fatalf("%s 不应被 colab-a 的 503 影响: %+v", name, v)
		}
	}
	if st.Len() != 3 {
		t.Fatalf("观察数 = %d", st.Len())
	}
}

// 旧 relay 视图迟到不能让健康度回退。
func TestRelayViewStaleSequenceDiscarded(t *testing.T) {
	now := time.Now()
	var st HealthViewStore
	st.Observe(HealthViewFrom503("colab-a", 5, now))
	if st.Observe(HealthViewFromBackendStatus(BackendStatus{Name: "colab-a", Listen: true}, 4, now.Add(time.Second))) {
		t.Fatal("旧序号的恢复视图应丢弃")
	}
	v, _ := st.Get("colab-a")
	if v.OK || v.Sequence != 5 {
		t.Fatalf("旧视图不应回退健康度: %+v", v)
	}
	if !st.Observe(HealthViewFromBackendStatus(BackendStatus{Name: "colab-a", Listen: true}, 6, now.Add(2*time.Second))) {
		t.Fatal("新序号恢复视图应落地")
	}
	v, _ = st.Get("colab-a")
	if !v.OK {
		t.Fatalf("新视图应恢复: %+v", v)
	}
}
