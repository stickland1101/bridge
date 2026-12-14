package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// handleCredSecretsPage serves the standalone credential-keyring import page.
// It is admin-only and requires the broker admin socket to be configured.
func (c *Collector) handleCredSecretsPage(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(c.cfg.CredBrokerSocket) == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := principalFrom(r)
	if !p.IsAdmin() {
		http.Error(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	_, _ = w.Write([]byte(credSecretsPage))
}

type credSecretsRequest struct {
	Action         string `json:"action"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Upstream       string `json:"upstream,omitempty"`
	AppID          int64  `json:"app_id,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	PrivateKey     string `json:"private_key,omitempty"`
	Token          string `json:"token,omitempty"`
	Username       string `json:"username,omitempty"`
	Replace        bool   `json:"replace,omitempty"`
}

// handleCredSecrets is the dash-side proxy to the broker's admin socket. It
// never writes the private key to disk or to the dash audit log.
func (c *Collector) handleCredSecrets(w http.ResponseWriter, r *http.Request) {
	socket := strings.TrimSpace(c.cfg.CredBrokerSocket)
	if socket == "" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		p := principalFrom(r)
		if !p.IsAdmin() {
			writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "需要管理员权限"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		list, err := credbroker.NewAdminClient(socket).ListSecrets(ctx)
		if err != nil {
			writeJSONStatus(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "cred-broker 不可达"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "entries": list})
	case http.MethodPost:
		if !c.requireAdmin(w, r, "cred-secret", "-") {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		defer r.Body.Close()
		var req credSecretsRequest
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体无效"})
			return
		}
		actor := "dash"
		if p := principalFrom(r); p != nil && p.User != "" {
			actor = "dash:" + p.User
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		client := credbroker.NewAdminClient(socket)
		switch strings.ToLower(strings.TrimSpace(req.Action)) {
		case "import", "update":
			replace := req.Replace || strings.EqualFold(req.Action, "update")
			info, err := client.PutSecret(ctx, actor, credbroker.SecretInput{
				Name: req.Name, Type: req.Type, Upstream: req.Upstream,
				AppID: req.AppID, InstallationID: req.InstallationID,
				PrivateKeyPEM: req.PrivateKey, Username: req.Username, Token: req.Token,
			}, replace)
			if err != nil {
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": clientErr(err)})
				return
			}
			c.audit(r, "cred-secret", req.Name, true, "import")
			writeJSON(w, map[string]any{"ok": true, "entry": info})
		case "delete":
			if err := client.DeleteSecret(ctx, actor, req.Name); err != nil {
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": clientErr(err)})
				return
			}
			c.audit(r, "cred-secret", req.Name, true, "delete")
			writeJSON(w, map[string]any{"ok": true})
		default:
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未知操作"})
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func clientErr(err error) string {
	msg := strings.ReplaceAll(err.Error(), "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		return "cred-broker 操作失败"
	}
	return msg
}

const credSecretsPage = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>bridge · 凭据库</title>
<style>
:root{--bg:#0b1020;--panel:#121a30;--line:#26324f;--text:#e8eefc;--muted:#93a1c4;--accent:#5b8cff;--bad:#ff6b7a;--ok:#4ade80}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 ui-sans-serif,system-ui,-apple-system,"Segoe UI",sans-serif}
.wrap{max-width:980px;margin:0 auto;padding:28px 18px 60px}h1{font-size:22px;margin:0 0 4px}h2{font-size:16px;margin:0 0 12px}
.muted{color:var(--muted)}.panel{background:var(--panel);border:1px solid var(--line);border-radius:14px;padding:18px;margin-top:16px}
label{display:block;margin:10px 0 4px;color:var(--muted);font-size:12px}
input,select,textarea{width:100%;background:#0c1326;color:var(--text);border:1px solid var(--line);border-radius:9px;padding:9px 11px;font:inherit}
textarea{min-height:150px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}
.row{display:grid;grid-template-columns:1fr 1fr;gap:12px}@media(max-width:700px){.row{grid-template-columns:1fr}}
button{background:var(--accent);color:#06122e;border:0;border-radius:9px;padding:9px 16px;font-weight:700;cursor:pointer}
button.secondary{background:#1b2744;color:var(--text);border:1px solid var(--line)}button.danger{background:transparent;color:var(--bad);border:1px solid #542534;padding:4px 9px;font-weight:600}
button:disabled{opacity:.55;cursor:not-allowed}.actions{display:flex;gap:10px;align-items:center;margin-top:14px;flex-wrap:wrap}
#msg{margin-top:12px;min-height:20px}#msg.ok{color:var(--ok)}#msg.bad{color:var(--bad)}
table{width:100%;border-collapse:collapse;margin-top:8px}th,td{text-align:left;padding:8px 6px;border-bottom:1px solid var(--line);font-size:13px;vertical-align:top}
th{color:var(--muted);font-weight:600}.mono{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}
.badge{display:inline-block;border:1px solid var(--line);border-radius:999px;padding:1px 8px;color:var(--muted);font-size:11px}
.notice{border-left:3px solid var(--accent);padding:8px 12px;background:#0e1730;color:var(--muted);border-radius:6px;margin:12px 0}
a{color:var(--accent)}
</style></head><body><div class="wrap">
<h1>凭据库</h1><div class="muted">GitHub App 私钥 / 静态 token 导入。私钥只经本地 0600 unix socket 发往 cred-broker，加密落盘；页面与接口永不回显私钥。</div>
<div class="notice">导入前确认：master key 已按 docs/cred-broker-secret-import-20261214.md 生成并离线备份。master key 丢失 = 全库不可解。</div>
<div class="panel">
<h2 id="formTitle">导入条目</h2>
<div class="row">
<div><label>名称（建议 cred/github_app/&lt;slug&gt;）</label><input id="name" autocomplete="off" placeholder="cred/github_app/bridge"></div>
<div><label>类型</label><select id="type"><option value="github_app">github_app</option><option value="git_pat">git_pat</option><option value="api_key">api_key</option></select></div>
</div>
<div class="row" id="appFields">
<div><label>App ID</label><input id="appid" inputmode="numeric" autocomplete="off" placeholder="123456"></div>
<div><label>Installation ID</label><input id="installid" inputmode="numeric" autocomplete="off" placeholder="12345678"></div>
</div>
<div id="keyField"><label>GitHub App 私钥 PEM（仅本次提交，不落浏览器存储）</label><textarea id="privatekey" spellcheck="false" autocomplete="off" placeholder="-----BEGIN RSA PRIVATE KEY-----"></textarea></div>
<div id="tokenField" hidden><label>静态 token（仅本次提交）</label><textarea id="token" spellcheck="false" autocomplete="off" style="min-height:80px"></textarea></div>
<label>上游 URL（可选，仅元数据提示）</label><input id="upstream" autocomplete="off" placeholder="https://github.com">
<div class="actions">
<button id="submit" type="button">导入</button>
<button id="update" class="secondary" type="button">覆盖更新</button>
<button id="reset" class="secondary" type="button">清空表单</button>
<span class="muted">viewer 无权访问；所有写操作要求 X-Bridge-Dash。</span>
</div>
<div id="msg" role="status"></div>
</div>
<div class="panel">
<div style="display:flex;justify-content:space-between;align-items:center;gap:12px"><h2 style="margin:0">已有条目</h2><button id="refresh" class="secondary" type="button">刷新</button></div>
<table><thead><tr><th>名称</th><th>类型</th><th>版本</th><th>指纹</th><th>App / Install</th><th></th></tr></thead><tbody id="rows"><tr><td colspan="6" class="muted">加载中…</td></tr></tbody></table>
</div>
<p><a href="./">返回 dash</a></p>
</div>
<script>
(function(){
  var API = location.pathname.replace(/\/+$/,'') + '/api/cred/secrets';
  var $ = function(id){return document.getElementById(id)};
  var busy = false;
  function msg(text, ok){ var el=$('msg'); el.textContent=text; el.className=ok?'ok':'bad'; }
  function esc(s){ return String(s==null?'':s).replace(/[&<>"']/g, function(c){return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]}) }
  function isGithub(){ return $('type').value === 'github_app' }
  function syncType(){ var g=isGithub(); $('appFields').hidden=!g; $('keyField').hidden=!g; $('tokenField').hidden=g; }
  function clearSecret(){ $('privatekey').value=''; $('token').value=''; }
  function payload(replace){
    var g=isGithub();
    return {
      action: replace ? 'update' : 'import', replace: !!replace,
      name: $('name').value.trim(), type: $('type').value,
      upstream: $('upstream').value.trim(),
      app_id: g ? Number($('appid').value||0) : 0,
      installation_id: g ? Number($('installid').value||0) : 0,
      private_key: g ? $('privatekey').value : '',
      token: g ? '' : $('token').value
    };
  }
  async function post(body){
    var res = await fetch(API, {method:'POST', credentials:'same-origin',
      headers:{'Content-Type':'application/json','X-Bridge-Dash':'1'}, body:JSON.stringify(body)});
    var out = {}; try{ out = await res.json() }catch(e){}
    if(!res.ok || !out.ok) throw new Error(out.error || ('HTTP '+res.status));
    return out;
  }
  async function load(){
    var res = await fetch(API, {credentials:'same-origin', cache:'no-store'});
    var out = {}; try{ out = await res.json() }catch(e){}
    if(!res.ok || !out.ok){ throw new Error(out.error || ('HTTP '+res.status)) }
    var rows = out.entries || []; var tb=$('rows');
    if(!rows.length){ tb.innerHTML='<tr><td colspan="6" class="muted">暂无条目</td></tr>'; return }
    tb.innerHTML = rows.map(function(e){
      var id = esc(e.name), app = e.type==='github_app' ? (String(e.app_id||'')+' / '+String(e.installation_id||'')) : '—';
      return '<tr><td class="mono">'+id+'</td><td><span class="badge">'+esc(e.type)+'</span></td><td>v'+esc(e.version)+'</td><td class="mono">'+esc(e.fingerprint)+'</td><td class="mono">'+app+'</td><td><button class="danger" type="button" data-del="'+id+'">删除</button></td></tr>';
    }).join('');
    tb.querySelectorAll('button[data-del]').forEach(function(b){
      b.addEventListener('click', async function(){
        var name=b.getAttribute('data-del');
        if(!confirm('删除 '+name+'？删除后下一次使用立即被拒绝。')) return;
        b.disabled=true;
        try{ await post({action:'delete',name:name}); msg('已删除 '+name, true); clearSecret(); await load(); }
        catch(e){ msg(e.message, false); b.disabled=false }
      });
    });
  }
  async function submit(replace){
    if(busy) return; busy=true;
    var buttons=[$('submit'),$('update')]; buttons.forEach(function(b){b.disabled=true});
    try{
      var out = await post(payload(replace));
      clearSecret();
      msg((replace?'已更新 ':'已导入 ')+out.entry.name+'（v'+out.entry.version+'，指纹 '+out.entry.fingerprint+'）', true);
      await load();
    }catch(e){ msg(e.message, false); }
    finally{ busy=false; buttons.forEach(function(b){b.disabled=false}) }
  }
  $('type').addEventListener('change', syncType);
  $('submit').addEventListener('click', function(){ submit(false) });
  $('update').addEventListener('click', function(){ submit(true) });
  $('reset').addEventListener('click', function(){ clearSecret(); msg('', true) });
  $('refresh').addEventListener('click', function(){ load().then(function(){msg('已刷新',true)}).catch(function(e){msg(e.message,false)}) });
  syncType();
  load().catch(function(e){ msg(e.message, false); $('rows').innerHTML='<tr><td colspan="6" class="muted">无法加载：'+esc(e.message)+'</td></tr>' });
})();
</script></body></html>`
