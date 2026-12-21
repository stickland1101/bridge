package dash

// 租约/后端稳定身份卡（P0）。
//
// 显示主键 = provider + region + 账号别名 + 租约短 id；host hex 只作为
// 小字副标，不参与身份判定。同一租约在 host 翻转（执行端重连换 IP/容器
// host）前后 Key() 不变，dash 卡片不会裂成两张。
//
// 账号别名取租约文件里的 account（轮转清单里的 primary/cozzy1141/...）。
// 拿不到时按约定回退到 backend 名 + 租约短 id，并用 AliasFallback 标出，
// 不编造账号名。

import "strings"

// LeaseIdentity 是一张身份卡的字段集合。
type LeaseIdentity struct {
	Provider      string
	Region        string
	AccountAlias  string
	LeaseIDShort  string
	HostHex       string // 只做小字副标，不进 Key()
	AliasFallback bool   // 账号别名缺失，用了 backend 名回退
}

// shortLeaseID 取租约 id 的前 8 位；空 id 返回 "-"。
func shortLeaseID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "-"
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// shortHostHex 把 host 压成 12 位小字副标；非 hex 字符原样保留但只取前 12 位。
func shortHostHex(host string) string {
	h := strings.TrimSpace(host)
	if h == "" {
		return ""
	}
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// MakeLeaseIdentity 从租约元数据构造身份卡。
func MakeLeaseIdentity(provider, region, account, backend, leaseID, host string) LeaseIdentity {
	alias := strings.TrimSpace(account)
	fallback := false
	if alias == "" {
		alias = strings.TrimSpace(backend)
		fallback = true
		if alias == "" {
			alias = "unknown"
		}
	}
	return LeaseIdentity{
		Provider:      strings.TrimSpace(provider),
		Region:        strings.TrimSpace(region),
		AccountAlias:  alias,
		LeaseIDShort:  shortLeaseID(leaseID),
		HostHex:       shortHostHex(host),
		AliasFallback: fallback,
	}
}

// Key 是稳定主键：provider/region/账号别名/租约短 id，明确不含 host。
func (i LeaseIdentity) Key() string {
	return strings.Join([]string{i.Provider, i.Region, i.AccountAlias, i.LeaseIDShort}, "/")
}

// Display 与 Key 一致，给卡片标题直接展示。
func (i LeaseIdentity) Display() string { return i.Key() }
