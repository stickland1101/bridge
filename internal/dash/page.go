package dash

// Page 是 bridge dash 的内嵌控制面板。
//
// 视觉语言参考 gpt-load 的 modern 前端：中性灰底、橙红强调色、语义化颜色
// token、双主题、细边框卡片与窄屏抽屉导航。页面刻意保持零前端工具链：
// HTML/CSS/JS 全部内联，部署单元仍然只是一个二进制加一个 token。
const Page = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
<meta name="theme-color" content="#ffffff">
<meta name="color-scheme" content="light dark">
<meta name="format-detection" content="telephone=no">
<title>bridge · 后端面板</title>
<script>
(function(){
  try{
    var t=localStorage.getItem('bridge.dash.theme');
    var dark=t==='dark'||((!t||t==='system')&&matchMedia('(prefers-color-scheme: dark)').matches);
    document.documentElement.dataset.theme=dark?'dark':'light';
    var m=document.querySelector('meta[name=theme-color]');
    if(m) m.content=dark?'#202020':'#ffffff';
  }catch(e){}
})();
</script>
<style>
:root{
  --font-sans:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif;
  --font-mono:ui-monospace,SFMono-Regular,Menlo,Consolas,"Liberation Mono",monospace;
  --canvas:#ffffff;
  --sidebar:#f0f0ed;
  --surface:#ffffff;
  --text:#1c1c1b;
  --muted:#6c6c67;
  --line:#e4e4df;
  --accent:#e84518;
  --action:#ff4f1f;
  --action-hover:#f04012;
  --on-action:#ffffff;
  --accent-soft:#fff3ed;
  --success:#1a9b55;
  --success-soft:#edf9f1;
  --danger:#dc3737;
  --danger-soft:#fff1f0;
  --warning:#b87408;
  --warning-soft:#fff8e8;
  --info:#377de2;
  --info-soft:#edf5ff;
  --control-border:#dcdcd6;
  --control-border-hover:#bdbdb5;
  --control-hover:color-mix(in srgb,var(--accent-soft) 40%,var(--surface));
  --subtle:color-mix(in srgb,var(--accent-soft) 15%,var(--surface));
  --track:color-mix(in srgb,#b9b9b1 18%,var(--surface));
  --track-border:color-mix(in srgb,#b9b9b1 28%,var(--surface));
  --overlay:rgb(24 20 18 / 35%);
  --shadow-control:0 1px 2px rgb(0 0 0 / 4%);
  --shadow-menu:0 8px 28px rgb(0 0 0 / 12%);
  --shadow-dialog:0 20px 75px rgb(0 0 0 / 20%);
  --shadow-focus:0 0 0 3px color-mix(in srgb,var(--accent) 15%,transparent);
  --radius-sm:6px;
  --radius-control:8px;
  --radius-panel:10px;
  --radius-dialog:12px;
  --fast:140ms;
  --sidebar-w:232px;
  --sidebar-collapsed:72px;
  --topbar-h:56px;
  --inset:32px;
  --scroll-thumb:#cacac3;
  color-scheme:light;
}
:root[data-theme=dark]{
  --canvas:#202020;
  --sidebar:#181818;
  --surface:#272727;
  --text:#f5f5f2;
  --muted:#b5b5b0;
  --line:#40403c;
  --accent:#ff845e;
  --accent-soft:#3e2a23;
  --success:#68d99a;
  --success-soft:#21362a;
  --danger:#ff8a80;
  --danger-soft:#3e2624;
  --warning:#f4bc52;
  --warning-soft:#3b321f;
  --info:#89b9ff;
  --info-soft:#233247;
  --control-border:#4a4a45;
  --control-border-hover:#5c5c55;
  --track:color-mix(in srgb,#b5b5b0 14%,var(--surface));
  --track-border:color-mix(in srgb,#b5b5b0 22%,var(--surface));
  --overlay:rgb(0 0 0 / 45%);
  --shadow-control:0 1px 2px rgb(0 0 0 / 20%);
  --shadow-menu:0 8px 28px rgb(0 0 0 / 38%);
  --shadow-dialog:0 20px 75px rgb(0 0 0 / 50%);
  --scroll-thumb:#565650;
  color-scheme:dark;
}
*{box-sizing:border-box}
html,body{height:100%}
body{
  margin:0;
  background:var(--canvas);
  color:var(--text);
  font-family:var(--font-sans);
  font-size:14px;
  line-height:1.6;
  overflow:hidden;
  min-width:320px;
  -webkit-font-smoothing:antialiased;
  -moz-osx-font-smoothing:grayscale;
}
button,input{font:inherit;color:inherit}
button{cursor:pointer;background:none;border:0;padding:0}
a{color:inherit;text-decoration:none}
h1,h2,h3,p,dl,dd,dt,ul{margin:0}
ul{padding:0;list-style:none}
svg{flex-shrink:0}
code{font-family:var(--font-mono);font-size:.94em;padding:1px 4px;border-radius:4px;background:var(--subtle);color:var(--text)}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px;box-shadow:var(--shadow-focus)}
.mono{font-family:var(--font-mono);font-variant-numeric:tabular-nums}
.bad{color:var(--danger)}
.dot{display:inline-block;width:7px;height:7px;border-radius:50%;background:var(--muted);flex:none}
.dot.ok{background:var(--success)}
.dot.bad{background:var(--danger)}

/* ---------- 框架：侧栏 + 主区 ---------- */
.shell{
  display:grid;
  grid-template-columns:var(--sidebar-w) minmax(0,1fr);
  height:100dvh;
  overflow:hidden;
  transition:grid-template-columns var(--fast) ease;
}
.shell.is-collapsed{grid-template-columns:var(--sidebar-collapsed) minmax(0,1fr)}
.sidebar{
  display:flex;
  flex-direction:column;
  height:100dvh;
  min-height:0;
  overflow-y:auto;
  overflow-x:hidden;
  padding:0 12px;
  border-right:1px solid var(--line);
  background:var(--sidebar);
  scrollbar-width:thin;
  scrollbar-color:var(--scroll-thumb) transparent;
}
.brand{
  display:flex;
  align-items:center;
  gap:10px;
  min-height:56px;
  padding:0 12px;
  margin-bottom:16px;
  border-radius:var(--radius-control);
  min-width:0;
}
.brand-mark{
  display:grid;
  place-items:center;
  width:28px;
  height:28px;
  flex:none;
  border-radius:8px;
  background:var(--accent-soft);
  color:var(--accent);
}
.brand-mark svg{width:18px;height:18px}
.brand-name{
  font-size:15px;
  font-weight:600;
  letter-spacing:-.02em;
  white-space:nowrap;
  overflow:hidden;
}
.brand-name small{margin-left:6px;color:var(--muted);font-size:11px;font-weight:500;letter-spacing:.04em}
.nav{display:grid;gap:4px}
.nav-label{
  margin:4px 12px 6px;
  color:var(--muted);
  font-size:11px;
  font-weight:500;
  letter-spacing:.04em;
  white-space:nowrap;
}
.nav-link{
  position:relative;
  display:flex;
  align-items:center;
  gap:12px;
  min-height:40px;
  padding:8px 12px;
  border-radius:var(--radius-control);
  color:var(--muted);
  font-size:14px;
  font-weight:500;
  white-space:nowrap;
  transition:background var(--fast),color var(--fast);
}
.nav-link svg{width:18px;height:18px}
.nav-link:hover{background:var(--surface);color:var(--text)}
.nav-link.is-active{background:var(--accent-soft);color:var(--accent);font-weight:600}
.nav-link.is-active::before{
  position:absolute;
  inset-block:25%;
  left:-12px;
  width:3px;
  border-radius:0 2px 2px 0;
  background:var(--action);
  content:"";
}
.nav-link:focus-visible{outline-offset:-2px}
.side-foot{margin-top:auto;padding:16px 4px 20px;display:grid;gap:8px;min-width:0}
.side-health{
  display:flex;
  align-items:center;
  gap:8px;
  padding:0 8px;
  color:var(--muted);
  font-size:12px;
  white-space:nowrap;
  min-width:0;
}
.side-health span:last-child{overflow:hidden;text-overflow:ellipsis}
.side-meta{
  display:flex;
  justify-content:space-between;
  gap:8px;
  padding:0 8px;
  color:var(--muted);
  font-size:11px;
  white-space:nowrap;
}
@media (min-width:761px){
  .is-collapsed .brand{justify-content:center;padding:0;margin-bottom:24px}
  .is-collapsed .brand-name,
  .is-collapsed .nav-label,
  .is-collapsed .nav-link span,
  .is-collapsed .side-health #sideText,
  .is-collapsed .side-meta{display:none}
  .is-collapsed .nav-link{justify-content:center;gap:0;padding:8px 0}
  .is-collapsed .side-foot{padding-inline:0;gap:12px}
  .is-collapsed .side-health{justify-content:center;padding:0}
}
.side-toggle{
  position:fixed;
  z-index:20;
  top:50dvh;
  left:var(--sidebar-w);
  display:grid;
  width:24px;
  height:44px;
  place-items:center;
  transform:translate(-50%,-50%);
  border-radius:8px;
  color:var(--muted);
  transition:left var(--fast) ease;
}
.side-toggle::before{
  position:absolute;
  inset:6px 4px;
  border:1px solid var(--line);
  border-radius:8px;
  background:var(--surface);
  content:"";
}
.side-toggle svg{position:relative;width:14px;height:14px;opacity:.65}
.side-toggle:hover svg{color:var(--accent);opacity:1}
.shell.is-collapsed .side-toggle{left:var(--sidebar-collapsed)}
.main{
  display:grid;
  grid-template-rows:var(--topbar-h) minmax(0,1fr);
  min-width:0;
  height:100dvh;
  min-height:0;
}

/* ---------- 顶栏 ---------- */
.topbar{
  display:flex;
  align-items:center;
  gap:12px;
  min-width:0;
  padding:0 var(--inset);
  border-bottom:1px solid var(--line);
  background:var(--surface);
}
.topbar h1{
  flex:1;
  min-width:0;
  overflow:hidden;
  white-space:nowrap;
  text-overflow:ellipsis;
  font-size:24px;
  font-weight:600;
  letter-spacing:-.035em;
  line-height:1.35;
}
.topbar-meta{display:flex;align-items:center;gap:8px;flex:none;color:var(--muted);font-size:11px;white-space:nowrap;font-variant-numeric:tabular-nums}
.topbar-divider{width:1px;height:20px;flex:none;background:var(--line)}
.toolbar{display:flex;align-items:center;gap:4px;flex:none}
.icon-btn{
  display:grid;
  place-items:center;
  width:36px;
  height:36px;
  flex:none;
  border:1px solid transparent;
  border-radius:var(--radius-control);
  color:var(--muted);
  transition:background var(--fast),color var(--fast),border-color var(--fast);
  touch-action:manipulation;
}
.icon-btn svg{width:18px;height:18px}
.icon-btn:hover{background:var(--control-hover);color:var(--text)}
.icon-btn:disabled{opacity:.5;cursor:default}
.icon-btn.spin svg{animation:spin 900ms linear infinite}
.burger{display:none}
.badge{
  display:inline-flex;
  align-items:center;
  gap:6px;
  min-height:24px;
  padding:2px 8px;
  border-radius:var(--radius-sm);
  background:var(--subtle);
  color:var(--muted);
  font-size:12px;
  font-weight:500;
  line-height:1.4;
  white-space:nowrap;
}
.badge .dot{width:6px;height:6px;background:currentColor}
.badge-success{background:var(--success-soft);color:var(--success)}
.badge-danger{background:var(--danger-soft);color:var(--danger)}
.badge-warning{background:var(--warning-soft);color:var(--warning)}
.badge-info{background:var(--info-soft);color:var(--info)}
.badge-outline{background:transparent;border:1px solid var(--line);color:var(--muted)}
.badge-xs{min-height:20px;padding:0 6px;font-size:11px;gap:5px}
.tag{
  display:inline-flex;
  align-items:center;
  height:20px;
  padding:0 6px;
  border:1px solid var(--line);
  border-radius:var(--radius-sm);
  color:var(--muted);
  font-size:11px;
  font-weight:500;
  white-space:nowrap;
}
.theme-wrap{position:relative}
.menu{
  position:absolute;
  z-index:50;
  top:calc(100% + 6px);
  right:0;
  min-width:168px;
  padding:4px;
  border:1px solid var(--line);
  border-radius:var(--radius-panel);
  background:var(--surface);
  box-shadow:var(--shadow-menu);
}
.menu[hidden]{display:none}
.menu button{
  display:flex;
  align-items:center;
  gap:8px;
  width:100%;
  min-height:32px;
  padding:4px 8px;
  border-radius:var(--radius-sm);
  color:var(--text);
  font-size:13px;
  text-align:left;
  white-space:nowrap;
}
.menu button:hover{background:var(--control-hover)}
.menu button:focus-visible{outline-offset:-2px}
.menu button svg{width:14px;height:14px;color:var(--muted)}
.menu button .check{margin-left:auto;color:var(--accent);opacity:0}
.menu button[aria-checked=true] .check{opacity:1}

/* ---------- 内容区 ---------- */
.content{
  position:relative;
  min-height:0;
  overflow-y:auto;
  overscroll-behavior:contain;
  padding:20px var(--inset) 36px;
  scroll-behavior:smooth;
  scrollbar-width:thin;
  scrollbar-color:var(--scroll-thumb) transparent;
}
.content::-webkit-scrollbar,.sidebar::-webkit-scrollbar,.tbl-wrap::-webkit-scrollbar{width:5px;height:5px}
.content::-webkit-scrollbar-thumb,.sidebar::-webkit-scrollbar-thumb,.tbl-wrap::-webkit-scrollbar-thumb{background:var(--scroll-thumb);border-radius:5px}
.content::-webkit-scrollbar-track,.sidebar::-webkit-scrollbar-track,.tbl-wrap::-webkit-scrollbar-track{background:transparent}
.content > .notice{margin-bottom:20px}
.view{display:grid;gap:12px;scroll-margin-top:20px}
.view + .view{margin-top:28px}
.section-bar{display:flex;justify-content:space-between;align-items:center;gap:12px;padding:0 2px;color:var(--muted);font-size:12px}
.reg-strip{font-size:12px;color:var(--muted);background:var(--control);border:1px solid var(--control-border);border-radius:8px;padding:8px 10px}
.reg-strip .ok{color:var(--success,#1a7f37)}
.reg-strip .bad{color:var(--danger,#c0392b)}
.device-bar{flex-wrap:wrap;gap:8px;margin-bottom:10px}
.device-bar label{display:inline-flex;align-items:center;gap:6px;cursor:pointer}
.device-actions{display:inline-flex;gap:6px;margin-left:6px}
.device-actions .btn{min-height:28px;padding:3px 9px;font-size:12px}
.dev-tabs{display:flex;gap:6px;margin:12px 0 8px}
.dev-tabs button{flex:1}
.dev-tabs button[aria-selected="true"]{border-color:var(--action);color:var(--text)}
.dev-code{white-space:pre-wrap;word-break:break-all;font:12px/1.6 ui-monospace,SFMono-Regular,Menlo,monospace;background:var(--control);border:1px solid var(--control-border);border-radius:8px;padding:10px;margin:6px 0}
.dev-form{display:grid;grid-template-columns:1fr 1fr;gap:10px;margin-top:10px}
.dev-form label{display:flex;flex-direction:column;gap:4px;font-size:12px;color:var(--muted)}
.dev-form input,.dev-form select{min-height:34px;padding:4px 8px;border-radius:8px;border:1px solid var(--control-border);background:var(--control);color:var(--text)}
.dev-form .wide{grid-column:1/-1}
@media (max-width:640px){.dev-form{grid-template-columns:1fr}.device-actions{width:100%;margin:8px 0 0}.dev-tabs button{min-height:40px}}
.section-bar .bad{font-weight:500}

/* ---------- 概览 ---------- */
.status-panel{
  display:grid;
  grid-template-columns:minmax(220px,1.5fr) repeat(4,minmax(0,1fr));
  align-items:center;
  padding:16px 0;
  border:1px solid var(--line);
  border-radius:var(--radius-panel);
  background:var(--surface);
}
.avail{display:grid;gap:8px;min-width:0;padding:0 20px}
.avail-top{display:flex;align-items:center;justify-content:space-between;gap:12px}
.avail-label{font-size:13px;font-weight:500;white-space:nowrap}
.avail-frac{display:flex;align-items:baseline;gap:6px;font-variant-numeric:tabular-nums;white-space:nowrap}
.avail-frac strong{font-size:24px;font-weight:600;letter-spacing:-.035em;line-height:1.3}
.avail-frac span{color:var(--muted);font-size:12px}
.segbar{
  display:flex;
  gap:2px;
  height:8px;
  overflow:hidden;
  border-radius:4px;
  background:var(--track);
  box-shadow:inset 0 0 0 1px var(--track-border);
}
.segbar i{display:block;flex:1;min-width:2px;background:var(--success)}
.segbar i.bad{background:var(--danger)}
.segbar i.none{background:transparent}
.avail p{color:var(--muted);font-size:12px;line-height:1.5;overflow-wrap:anywhere}
.fact{display:grid;gap:3px;min-width:0;padding:0 20px;border-left:1px solid var(--line)}
.fact-label{color:var(--muted);font-size:12px;white-space:nowrap}
.fact strong{font-size:24px;font-weight:600;letter-spacing:-.035em;line-height:1.3;font-variant-numeric:tabular-nums;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.fact .sub{color:var(--muted);font-size:11px;line-height:1.45;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.fact.is-warn strong{color:var(--warning)}
.fact.is-bad strong{color:var(--danger)}
.pool-split{grid-column:1/-1;display:flex;flex-wrap:wrap;align-items:center;gap:8px 14px;padding:12px 20px 0;margin-top:12px;border-top:1px solid var(--line);font-size:12px;color:var(--muted)}
.pool-split[hidden]{display:none}
.pool-chip{display:inline-flex;align-items:baseline;gap:6px;padding:3px 9px;border:1px solid var(--line);border-radius:999px;background:var(--surface);white-space:nowrap}
.pool-chip strong{color:var(--text);font-weight:600}
.pool-chip.is-incomplete{border-color:color-mix(in srgb,var(--warning) 45%,var(--line))}
.pool-chip .bad{color:var(--warning)}
.pool-chip .is-bad{color:var(--danger)}
.recon{grid-column:1/-1;display:grid;gap:10px;padding:12px 20px 0;margin-top:12px;border-top:1px solid var(--line);font-size:12px;color:var(--muted)}
.recon[hidden]{display:none}
.recon-head{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px}
.recon-head strong{color:var(--text);font-weight:600}
.recon-head .bad{color:var(--danger)}
.recon-head .ok{color:var(--muted)}
.recon-grid{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px}
.recon-src{display:flex;flex-direction:column;gap:3px;min-width:0;padding:8px 10px;border:1px solid var(--line);border-radius:8px;background:var(--surface)}
.recon-src.is-bad{border-color:color-mix(in srgb,var(--danger) 45%,var(--line))}
.recon-src.is-bad strong{color:var(--danger)}
.recon-src strong{font-size:18px;line-height:1.1;color:var(--text);font-variant-numeric:tabular-nums}
.recon-label{color:var(--text);font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.recon-meta,.recon-unit{color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.recon-checks{display:flex;flex-wrap:wrap;gap:6px 12px}
.recon-check{color:var(--muted)}
.recon-check.is-bad{color:var(--danger)}
@media (max-width:760px){.recon{padding:10px 16px 0}.recon-grid{grid-template-columns:1fr}}

/* ---------- 后端卡片 ---------- */
.grid{display:grid;grid-template-columns:1fr;gap:16px;align-items:start}
/* 离线折叠区：默认收起，只露一行区头（含离线台数）；点开才渲染离线卡片。 */
.offline-group{margin-top:16px;border:1px solid var(--line);border-radius:var(--radius-panel);background:var(--surface)}
.offline-head{display:flex;align-items:center;gap:10px;width:100%;min-height:44px;padding:10px 16px;border:0;background:transparent;color:var(--text);font:inherit;font-size:13px;font-weight:600;text-align:left;cursor:pointer}
.offline-head:hover{background:color-mix(in srgb,var(--accent) 6%,transparent)}
.offline-title{flex:none}
.offline-note{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--muted);font-weight:400;font-size:12px}
.offline-chev{flex:none;display:inline-flex;color:var(--muted)}
.offline-head[aria-expanded="true"] .offline-chev svg{transform:rotate(180deg)}
.offline-grid{margin:0;padding:0 16px 16px}
.card{
  container-type:inline-size;
  min-width:0;
  overflow:hidden;
  border:1px solid var(--line);
  border-radius:var(--radius-panel);
  background:
    radial-gradient(ellipse at 100% 0,color-mix(in srgb,var(--accent) 5%,transparent),transparent 58%),
    var(--surface);
}
.card-head{display:flex;align-items:flex-start;justify-content:space-between;gap:16px;padding:16px 20px 0}
.card-id{min-width:0}
.card-name{display:flex;align-items:center;flex-wrap:wrap;gap:8px;min-width:0}
.card-name h2{font-size:15px;font-weight:600;line-height:1.4;letter-spacing:-.01em;overflow-wrap:anywhere}
.card-endpoint{margin-top:4px;max-width:100%;overflow:hidden;white-space:nowrap;text-overflow:ellipsis;color:var(--muted);font-size:12px}
.card-side{display:flex;flex-direction:column;align-items:flex-end;gap:1px;flex:none;color:var(--muted);font-size:12px;line-height:1.5;white-space:nowrap;font-variant-numeric:tabular-nums}
/* 卡片默认折叠：头部常驻，卡体（仪表/画像/进程）展开时才渲染 */
.card-toggle{
  margin-top:7px;
  min-height:26px;
  padding:2px 10px;
  border:1px solid var(--line);
  border-radius:999px;
  background:transparent;
  color:var(--muted);
  font:inherit;
  font-size:11px;
  cursor:pointer;
  transition:background var(--fast),color var(--fast),border-color var(--fast);
}
.card-toggle:hover{background:var(--subtle);border-color:color-mix(in srgb,var(--accent) 28%,var(--line));color:var(--text)}
.card-toggle:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.card-peek{margin-top:5px;color:var(--muted);font-size:11px;line-height:1.5;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-variant-numeric:tabular-nums}
.card.card-open .card-body{margin-top:12px;border-top:1px solid color-mix(in srgb,var(--line) 62%,transparent)}
.card-body .more{margin-top:14px}
.card-body .more summary{padding:0}
.card-body .more-body{padding:2px 0 0}
/* 卡片窗口：滚到底部哨兵时再补下一批 */
.grid-end{grid-column:1/-1;display:grid;padding:2px 0}
.grid-more{
  width:100%;
  min-height:42px;
  border:1px dashed var(--line);
  border-radius:var(--radius-control);
  background:transparent;
  color:var(--muted);
  font:inherit;
  font-size:12px;
  cursor:pointer;
  transition:background var(--fast),color var(--fast);
}
.grid-more:hover{background:var(--subtle);color:var(--text)}
.grid-note{text-align:center;color:var(--muted);font-size:11px;line-height:1.6}
/* 分页条：长表只渲染当前页 */
.pager{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;margin:0 0 8px;color:var(--muted);font-size:11px;line-height:1.6}
.pager-info{font-variant-numeric:tabular-nums}
.pager-btns{display:flex;align-items:center;gap:6px}
.pager-btns .btn[disabled]{opacity:.4;cursor:default}
.pager-btns .btn svg{width:14px;height:14px}
.qlist .pager{padding:0 0 8px}
.card-body{padding:14px 20px 18px;min-width:0}
.card-meta{display:flex;flex-wrap:wrap;gap:4px 14px;margin-bottom:14px;color:var(--muted);font-size:12px;line-height:1.5}
.card-meta b{color:var(--text);font-weight:500}
.meters{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 20px}
.meter{display:grid;gap:6px;min-width:0}
.meter-top{display:flex;align-items:baseline;justify-content:space-between;gap:8px;font-size:12px;line-height:1.4}
.meter-top span{color:var(--muted);white-space:nowrap}
.meter-top b{font-weight:500;font-size:12px;font-variant-numeric:tabular-nums;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.track{height:6px;overflow:hidden;border-radius:6px;background:var(--track);box-shadow:inset 0 0 0 1px var(--track-border)}
.track i{display:block;height:100%;border-radius:inherit;background:var(--success);transition:width 240ms ease}
.track i.warn{background:var(--warning)}
.track i.bad{background:var(--danger)}
.chart{margin-top:16px}
.chart svg{display:block;width:100%;height:80px}
.chart-empty{
  display:grid;
  place-items:center;
  height:80px;
  border:1px dashed var(--line);
  border-radius:var(--radius-control);
  color:var(--muted);
  font-size:11px;
}
.legend{display:flex;align-items:center;flex-wrap:wrap;gap:4px 12px;margin-top:6px;color:var(--muted);font-size:11px}
.chip::before{
  display:inline-block;
  width:12px;
  height:2px;
  margin-right:5px;
  vertical-align:middle;
  border-radius:1px;
  background:var(--accent);
  content:"";
}
.chip.dash::before{background:repeating-linear-gradient(90deg,var(--warning) 0 3px,transparent 3px 6px)}
.legend-note{margin-left:auto;white-space:nowrap}
.more{margin-top:16px;border-top:1px solid var(--line)}
.more summary{
  display:flex;
  align-items:center;
  gap:8px;
  min-height:40px;
  padding:0 20px;
  color:var(--muted);
  font-size:12px;
  font-weight:500;
  cursor:pointer;
  list-style:none;
  user-select:none;
}
.more summary::-webkit-details-marker{display:none}
.more summary:hover{background:var(--subtle);color:var(--text)}
.more summary .chev{margin-left:auto;width:14px;height:14px;transition:transform var(--fast)}
.more[open] summary .chev{transform:rotate(180deg)}
.more-body{display:grid;gap:16px;padding:2px 20px 18px}
.kv{display:grid;grid-template-columns:repeat(auto-fit,minmax(170px,1fr));gap:8px 20px}
.kv div{display:flex;gap:8px;min-width:0;font-size:12px;line-height:1.5}
.kv dt{flex:none;color:var(--muted)}
.kv dd{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.tbl-head{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:8px;color:var(--muted);font-size:11px}
.agent-count{color:var(--accent)}
.tbl-wrap{overflow-x:auto;border:1px solid var(--line);border-radius:var(--radius-control);scrollbar-width:thin}
.tbl{width:100%;min-width:380px;border-collapse:collapse;font-size:12px}
.tbl th{
  padding:6px 8px;
  border-bottom:1px solid var(--line);
  background:var(--subtle);
  color:var(--muted);
  font-size:11px;
  font-weight:500;
  letter-spacing:.02em;
  text-align:left;
  white-space:nowrap;
}
.tbl td{padding:6px 8px;border-bottom:1px solid color-mix(in srgb,var(--line) 60%,transparent);vertical-align:middle}
.tbl tr:last-child td{border-bottom:0}
.tbl tbody tr:hover{background:var(--subtle)}
.tbl .num{text-align:right;font-variant-numeric:tabular-nums;white-space:nowrap}
.tbl .cmd{width:100%;max-width:0;overflow:hidden;white-space:nowrap;text-overflow:ellipsis;font-family:var(--font-mono);font-size:11px;color:var(--muted)}
.tbl tr.agent .cmd{color:var(--text)}
.tbl .act{width:1%;white-space:nowrap;text-align:right}
.agent-mark{color:var(--accent);font-size:9px;vertical-align:1px}
.tbl-empty{padding:16px;border:1px dashed var(--line);border-radius:var(--radius-control);color:var(--muted);font-size:12px;text-align:center}
.kill{
  display:inline-grid;
  place-items:center;
  width:28px;
  height:28px;
  border:1px solid transparent;
  border-radius:var(--radius-sm);
  color:var(--muted);
  transition:background var(--fast),color var(--fast),border-color var(--fast);
  touch-action:manipulation;
}
.kill svg{width:14px;height:14px}
.kill:hover{background:var(--danger-soft);border-color:color-mix(in srgb,var(--danger) 30%,transparent);color:var(--danger)}
@container (max-width:410px){
  .col-opt{display:none}
  .tbl{min-width:0}
}

/* ---------- 串行闸门 ---------- */
.panel{border:1px solid var(--line);border-radius:var(--radius-panel);background:var(--surface);min-width:0}
.panel-head{display:flex;align-items:center;justify-content:space-between;gap:16px;padding:16px 20px;border-bottom:1px solid var(--line)}
.panel-head h2{font-size:15px;font-weight:600;letter-spacing:-.01em}
.panel-head p{margin-top:2px;color:var(--muted);font-size:12px}
.panel-body{display:grid;gap:16px;padding:16px 20px 18px}
.qfacts{display:flex;flex-wrap:wrap;gap:8px 28px}
.qfacts div{display:flex;align-items:baseline;gap:6px}
.qfacts span{color:var(--muted);font-size:12px}
.qfacts strong{font-size:15px;font-weight:600;font-variant-numeric:tabular-nums}
.qlist{display:grid;overflow:hidden;border:1px solid var(--line);border-radius:var(--radius-control)}
.qrow{display:flex;align-items:center;gap:12px;min-height:36px;padding:6px 12px;font-size:12px}
.qrow + .qrow{border-top:1px solid var(--line)}
.qrow .when{min-width:44px;color:var(--muted);font-variant-numeric:tabular-nums}
.qrow .cmd{flex:1;min-width:0;overflow:hidden;white-space:nowrap;text-overflow:ellipsis;font-family:var(--font-mono);font-size:11px}
.qrow .pid{color:var(--muted);font-family:var(--font-mono)}
.q-ts{color:var(--muted);font-size:11px}
.empty-inline{padding:20px;border:1px dashed var(--line);border-radius:var(--radius-control);color:var(--muted);font-size:12px;text-align:center}

/* ---------- 提示 / 空态 ---------- */
.notice{
  display:flex;
  align-items:flex-start;
  gap:10px;
  padding:10px 12px;
  border:1px solid color-mix(in srgb,var(--info) 22%,var(--line));
  border-radius:var(--radius-control);
  background:var(--info-soft);
  color:var(--info);
  font-size:12px;
  line-height:1.55;
}
.notice.danger{border-color:color-mix(in srgb,var(--danger) 26%,var(--line));background:var(--danger-soft);color:var(--danger)}
.notice.warning{border-color:color-mix(in srgb,var(--warning) 26%,var(--line));background:var(--warning-soft);color:var(--warning)}
.notice svg{width:16px;height:16px;margin-top:1px;flex:none}
.notice .grow{flex:1;min-width:0;overflow-wrap:anywhere}
.notice .btn{flex:none;min-height:28px;padding:2px 10px;font-size:12px;box-shadow:none}
.empty-state{
  display:grid;
  justify-items:center;
  gap:8px;
  padding:56px 20px;
  border:1px dashed var(--line);
  border-radius:var(--radius-panel);
  background:var(--surface);
  color:var(--muted);
  text-align:center;
}
.empty-state svg{width:28px;height:28px;opacity:.55}
.empty-state strong{font-size:15px;font-weight:600;color:var(--text)}
.empty-state p{max-width:440px;font-size:12px;overflow-wrap:anywhere}
.spinner{width:18px;height:18px;border:2px solid var(--line);border-top-color:var(--accent);border-radius:50%;animation:spin 900ms linear infinite}
.foot{
  display:flex;
  flex-wrap:wrap;
  justify-content:space-between;
  gap:8px 16px;
  margin-top:28px;
  padding-top:12px;
  border-top:1px solid var(--line);
  color:var(--muted);
  font-size:11px;
}
.foot .bad{width:100%}

/* ---------- 弹窗 / toast / 遮罩 ---------- */
.btn{
  display:inline-flex;
  align-items:center;
  justify-content:center;
  gap:6px;
  min-height:36px;
  padding:6px 14px;
  border:1px solid var(--control-border);
  border-radius:var(--radius-control);
  background:var(--surface);
  color:var(--text);
  font-size:13px;
  font-weight:500;
  box-shadow:var(--shadow-control);
  transition:background var(--fast),border-color var(--fast),color var(--fast);
  touch-action:manipulation;
}
.btn:hover{background:var(--control-hover);border-color:var(--control-border-hover)}
.btn.primary{background:var(--action);border-color:var(--action);color:var(--on-action)}
.btn.primary:hover{background:var(--action-hover);border-color:var(--action-hover)}
.btn.danger{background:var(--danger-soft);border-color:color-mix(in srgb,var(--danger) 26%,transparent);color:var(--danger);box-shadow:none}
.btn.danger:hover{border-color:var(--danger)}
.btn:disabled{opacity:.55;cursor:not-allowed}
.btn.small{min-height:30px;padding:4px 12px;font-size:12px}
.modal{position:fixed;z-index:40;inset:0;display:grid;place-items:center;padding:16px;background:var(--overlay);animation:fade var(--fast) ease}
.modal[hidden]{display:none}
.dialog{
  width:min(440px,100%);
  max-height:calc(100dvh - 32px);
  overflow:auto;
  border:1px solid var(--line);
  border-radius:var(--radius-dialog);
  background:var(--surface);
  box-shadow:var(--shadow-dialog);
  animation:pop var(--fast) ease;
}
.dialog-head{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:16px 20px 0}
.dialog-head h3{font-size:15px;font-weight:600}
.dialog-head .icon-btn{width:28px;height:28px;margin-right:-4px}
.dialog-head .icon-btn svg{width:16px;height:16px}
.dialog-body{padding:10px 20px 0;color:var(--muted);font-size:13px;line-height:1.65;overflow-wrap:anywhere}
.dialog-body b{color:var(--text);font-weight:600}
.dialog-cmd{
  margin:10px 0;
  padding:8px 10px;
  border:1px solid var(--line);
  border-radius:var(--radius-sm);
  background:var(--subtle);
  color:var(--text);
  font-family:var(--font-mono);
  font-size:11px;
  line-height:1.5;
  overflow-wrap:anywhere;
}
.dialog-hint{margin-top:8px;font-size:12px}
.dialog-foot{display:flex;justify-content:flex-end;gap:8px;padding:20px}
body.modal-open .content{overflow:hidden}
.toast{
  position:fixed;
  z-index:65;
  top:8px;
  left:50%;
  display:flex;
  align-items:center;
  gap:8px;
  max-width:min(480px,calc(100vw - 32px));
  padding:8px 12px;
  border:1px solid var(--line);
  border-radius:var(--radius-control);
  background:var(--surface);
  box-shadow:var(--shadow-control);
  color:var(--text);
  font-size:12px;
  line-height:1.5;
  opacity:0;
  pointer-events:none;
  transform:translate(-50%,-8px);
  transition:opacity var(--fast),transform var(--fast);
  overflow-wrap:anywhere;
}
.toast.show{opacity:1;transform:translate(-50%,0)}
.toast.success{border-color:color-mix(in srgb,var(--success) 32%,transparent);background:var(--success-soft);color:var(--success)}
.toast.danger{border-color:color-mix(in srgb,var(--danger) 32%,transparent);background:var(--danger-soft);color:var(--danger)}
.toast .dot{background:var(--muted)}
.toast.success .dot{background:var(--success)}
.toast.danger .dot{background:var(--danger)}
.scrim{display:none}

@keyframes spin{to{transform:rotate(360deg)}}
@keyframes fade{from{opacity:0}}
@keyframes pop{from{opacity:0;transform:translateY(6px) scale(.99)}}

/* ---------- 响应式 ---------- */
@media (min-width:1150px){
  .grid{grid-template-columns:repeat(2,minmax(0,1fr))}
}
@media (min-width:1600px){
  .grid{grid-template-columns:repeat(3,minmax(0,1fr))}
}
@media (max-width:1150px){
  :root{--inset:24px}
  .status-panel{grid-template-columns:repeat(4,minmax(0,1fr));padding:12px 0}
  .avail{grid-column:1/-1;gap:6px;padding:0 20px 14px}
  .avail + .fact{border-left:0}
  .fact{padding:0 20px}
}
@media (max-width:760px){
  :root{--inset:16px}
  .shell{display:block;height:100dvh}
  .sidebar{
    position:fixed;
    z-index:30;
    inset:0 auto 0 0;
    width:min(280px,calc(100vw - 40px));
    height:100dvh;
    padding:0 12px;
    padding-top:env(safe-area-inset-top);
    padding-bottom:env(safe-area-inset-bottom);
    transform:translateX(-100%);
    transition:transform var(--fast) ease;
    box-shadow:var(--shadow-dialog);
  }
  body.nav-open .sidebar{transform:none}
  .brand{min-height:56px;margin-bottom:20px}
  .nav-link{min-height:44px;font-size:15px}
  .side-toggle{display:none}
  .scrim{
    display:block;
    position:fixed;
    z-index:29;
    inset:0;
    background:var(--overlay);
    opacity:0;
    pointer-events:none;
    transition:opacity var(--fast) ease;
  }
  body.nav-open .scrim{opacity:1;pointer-events:auto}
  .main{grid-template-rows:auto minmax(0,1fr);height:100dvh}
  .topbar{gap:8px;min-height:56px;padding:0 16px;padding-top:env(safe-area-inset-top)}
  .topbar h1{font-size:15px;letter-spacing:-.02em}
  .topbar-meta,.topbar-divider,#health{display:none}
  .burger{display:grid;width:40px;height:40px;margin-left:-6px}
  .icon-btn{width:40px;height:40px}
  .content{padding:16px 16px 28px;padding-bottom:max(28px,env(safe-area-inset-bottom))}
  .content > .notice{margin-bottom:16px}
  .view + .view{margin-top:20px}
  .status-panel{grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 0;padding:12px 0}
  .avail{padding:2px 16px 12px}
  .fact{padding:0 16px}
  .fact:nth-child(4){border-left:0}
  .pool-split{padding:10px 16px 0}
  .fact strong{font-size:20px}
  .avail-frac strong{font-size:22px}
  .grid{grid-template-columns:minmax(0,1fr);gap:12px}
  .card-head{padding:14px 16px 0}
  .card-body{padding:12px 16px 16px}
  .meters{gap:12px 16px}
  .more summary{padding:0 16px}
  .more-body{padding:2px 16px 16px}
  .panel-head{padding:14px 16px}
  .panel-body{padding:14px 16px 16px}
  .qrow{gap:8px;padding:6px 10px}
  .qrow .when{min-width:36px}
  .dialog-foot .btn{flex:1;min-height:40px}
  .toast{top:calc(8px + env(safe-area-inset-top))}
}
/* 触屏尺寸和窄屏文字覆盖：表格继续使用已有横向滚动容器。 */
@media (max-width:640px){
  body{font-size:14px}
  .icon-btn,.burger{width:44px;height:44px}
  .dialog-head .icon-btn{width:44px;height:44px}
  .more summary{min-height:44px}
  .kill{width:44px;height:44px}
  .btn,.btn.small{min-height:44px;padding:8px 14px;font-size:14px}
  .btn.danger,.mini-btn{min-height:44px;padding:8px 12px;font-size:14px}
  .filter-chip{min-height:44px;padding:8px 12px;font-size:14px}
  .input{min-height:44px;padding:8px 10px;font-size:14px}
  input[type=checkbox]{width:20px;height:20px}
  .log-tools,.fail-toolbar{gap:8px}
  .log-tools label,.fail-toolbar label,.sched-grid label{font-size:14px}
  .src-row{align-items:flex-start;gap:8px;padding:10px 0}
  .src-row .src-name{min-width:76px}
  .src-row .src-path{flex:1;min-width:0;max-width:none;white-space:normal;overflow-wrap:anywhere}
  .src-add .input{min-width:0;width:100%}
  .src-add .btn{width:100%}
  .tbl-wrap{max-width:100%;overflow-x:auto;-webkit-overflow-scrolling:touch}
  .tbl{font-size:14px}
  .tbl th{font-size:14px;padding:10px 8px}
  .tbl td{padding:10px 8px}
  .tbl .cmd{font-size:14px;overflow-wrap:anywhere;white-space:normal}
  .kv dd,.card-endpoint{white-space:normal;overflow-wrap:anywhere}
  .sess-card-head .sid{font-size:14px;overflow-wrap:anywhere}
  .place-target{min-height:44px;padding:10px 12px}
  .menu button{min-height:44px;font-size:14px}
}
:root[data-device=mobile] .nav-link{min-height:44px}

@media (prefers-reduced-motion:reduce){
  *,*::before,*::after{animation:none!important;transition:none!important}
  .content{scroll-behavior:auto}
}
/* —— 日志与管理页 —— */
.log-tools{display:flex;flex-wrap:wrap;align-items:center;gap:12px;margin-bottom:12px}
.log-tools label{display:inline-flex;align-items:center;gap:6px;color:var(--muted);font-size:12px}
.input{
  min-height:32px;padding:4px 8px;border:1px solid var(--control-border);
  border-radius:var(--radius-sm);background:var(--surface);color:var(--text);
  font-size:12px;font-family:inherit;
}
.input:focus{outline:none;box-shadow:var(--shadow-focus);border-color:var(--accent)}
.log-tools .chk{gap:4px}
.log-view{
  margin:0;padding:12px 14px;min-height:320px;max-height:60vh;overflow:auto;
  background:var(--subtle);border:1px solid var(--line);border-radius:var(--radius-sm);
  font-family:var(--font-mono);font-size:12px;line-height:1.55;color:var(--text);
  white-space:pre;word-break:break-all;tab-size:2;
}
.log-view .lv-err{color:var(--danger)}
  #logs .log-tools .input{min-height:44px}
  .log-line{white-space:pre-wrap;word-break:break-all}
  .log-event{padding:6px 10px;margin:0 0 8px;border:1px solid var(--line);border-radius:8px;background:var(--surface);font-size:12px}
.log-view .lv-warn{color:var(--warning)}
.log-meta{margin:8px 0 0;color:var(--muted);font-size:12px;font-family:var(--font-mono);word-break:break-all}
.log-sources-admin{margin-top:14px;padding-top:14px;border-top:1px solid var(--line)}
.src-row{display:flex;align-items:center;gap:10px;flex-wrap:wrap;padding:6px 0;font-size:12px}
.src-row .src-name{font-weight:600;min-width:90px}
.src-row .src-path{color:var(--muted);font-family:var(--font-mono);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:360px}
.src-add{display:flex;gap:8px;flex-wrap:wrap;margin-top:8px}
.src-add .input{flex:1;min-width:160px}
.user-row,.audit-row{display:flex;align-items:center;gap:10px;flex-wrap:wrap;padding:9px 0;border-bottom:1px solid var(--line);font-size:13px}
.user-row:last-child,.audit-row:last-child{border-bottom:none}
.user-row .u-name{font-weight:600;min-width:110px;font-family:var(--font-mono)}
.audit-row .a-ts{color:var(--muted);font-family:var(--font-mono);min-width:150px}
.audit-row .a-act{font-family:var(--font-mono);font-weight:600}
.audit-row .a-ok{min-width:42px}
.role-pill{display:inline-block;padding:1px 8px;border-radius:999px;font-size:11px;font-weight:600}
.role-admin{background:var(--accent-soft);color:var(--accent)}
.role-viewer{background:var(--info-soft);color:var(--info)}
.mini-btn{min-height:26px;padding:2px 9px;font-size:11px}
/* —— 设置页：调度策略表单 / 三道负载门 —— */
.sched-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(210px,1fr));gap:8px 16px;margin:8px 0}
.sched-grid label{display:flex;flex-direction:column;gap:2px;min-width:0;color:var(--muted);font-size:12px}
.sched-grid .input{width:100%}
.sched-group{margin-top:14px;padding-top:12px;border-top:1px solid var(--line)}
.sched-group h3{font-size:13px;font-weight:600;margin-bottom:4px}
.sched-group textarea{width:100%;min-height:74px;resize:vertical;font-family:var(--font-mono);font-size:11px}
.gate-row{display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 12px;padding:7px 0;font-size:12px;border-bottom:1px solid var(--line)}
.gate-row:last-child{border-bottom:0}
.gate-row b{font-variant-numeric:tabular-nums;color:var(--accent)}
.gate-row span{color:var(--muted);overflow-wrap:anywhere}
.sched-inline{display:flex;align-items:center;gap:6px;color:var(--muted);font-size:12px}

/* —— 执行端安装 —— */
.exec-grid{display:grid;gap:12px}
.exec-profiles{display:flex;flex-wrap:wrap;gap:8px;align-items:center}
.exec-chip{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:4px 11px;border:1px solid var(--control-border);border-radius:999px;background:var(--surface);color:var(--text);font-size:12px;cursor:pointer}
.exec-chip:hover{border-color:var(--control-border-hover);background:var(--control-hover)}
.exec-chip.is-active{border-color:var(--accent);background:var(--accent-soft);color:var(--accent);font-weight:600}
.exec-units{display:grid;gap:8px}
.exec-unit{display:flex;align-items:flex-start;gap:10px;padding:9px 11px;border:1px solid var(--line);border-radius:var(--radius-control);background:var(--surface)}
.exec-unit .chk{margin:2px 0 0;flex:none}
.exec-unit .meta{flex:1;min-width:0}
.exec-unit .headline{display:flex;flex-wrap:wrap;align-items:center;gap:6px;font-size:13px;font-weight:600}
.exec-unit .desc{color:var(--muted);font-size:12px;line-height:1.5;overflow-wrap:anywhere}
.exec-tag{display:inline-block;padding:1px 7px;border-radius:999px;background:var(--track);color:var(--muted);font-size:10px;font-weight:600;line-height:1.6}
.exec-tag.required{background:var(--warning-soft);color:var(--warning)}
.exec-tag.overlay{background:var(--info-soft);color:var(--info)}
.exec-import{display:grid;grid-template-columns:170px minmax(0,1fr) auto;gap:8px;align-items:end}
.exec-import label{display:flex;flex-direction:column;gap:3px;color:var(--muted);font-size:12px;min-width:0}
@media(max-width:760px){.exec-import{grid-template-columns:1fr}.exec-unit{padding:10px}.exec-chip{min-height:40px}}

/* —— 会话生命周期 / 失败事件 —— */
.sess-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(330px,1fr));gap:14px;align-items:start}
.share-full{width:100%}
.share-meta{display:flex;flex-wrap:wrap;gap:8px 20px}
.share-actions{display:flex;gap:8px;flex-wrap:wrap;margin-top:12px}
.sess-card{padding:0;overflow:hidden}
.sess-card-head{display:flex;align-items:center;justify-content:space-between;gap:10px;padding:12px 14px;border-bottom:1px solid var(--line)}
.sess-card-head .sid{font-family:var(--font-mono);font-size:12px;font-weight:600}
.sess-card-head .meta{color:var(--muted);font-size:11px;font-variant-numeric:tabular-nums}
.sess-card-body{padding:12px 14px}
.state-pill{display:inline-flex;align-items:center;gap:5px;padding:2px 8px;border-radius:999px;font-size:11px;font-weight:600}
.state-success{background:var(--success-soft);color:var(--success)}
.state-failed{background:var(--danger-soft);color:var(--danger)}
.state-fallback{background:var(--warning-soft);color:var(--warning)}
.state-running{background:var(--info-soft);color:var(--info)}
.state-lost{background:var(--danger-soft);color:var(--danger)}
.place-bar{margin-top:10px;padding:10px 12px;border:1px dashed var(--line);border-radius:10px;background:var(--panel)}
.place-hint{color:var(--muted);font-size:12px;margin-bottom:8px;line-height:1.5}
.place-targets{display:flex;gap:8px;flex-wrap:wrap}
.place-target{padding:5px 12px;border:1px solid var(--line);border-radius:999px;font-size:12px;cursor:copy;user-select:none;background:var(--bg)}
.place-target.over{border-color:var(--info);background:var(--info-soft);box-shadow:0 0 0 1px var(--info)}
.place-target small{color:var(--muted);margin-left:4px}
.sess-card[draggable=true]{cursor:grab}
.sess-card.dragging{opacity:.55}
.pin-badge{display:inline-flex;align-items:center;gap:4px;padding:1px 8px;border-radius:999px;background:var(--info-soft);color:var(--info);font-size:11px;font-weight:600}
.timeline{list-style:none;margin:4px 0 0;padding:0}
.tl-item{position:relative;display:flex;align-items:flex-start;gap:10px;padding:5px 0;font-size:12px}
.tl-item::before{content:"";position:absolute;left:5px;top:0;bottom:0;width:1px;background:var(--line)}
.tl-item:first-child::before{top:12px}
.tl-item:last-child::before{bottom:auto;height:12px}
.tl-dot{position:relative;z-index:1;width:11px;height:11px;margin-top:3px;border-radius:50%;background:var(--muted);border:2px solid var(--surface);box-shadow:0 0 0 1px var(--line);flex:none}
.tl-dot.ok{background:var(--success)}
.tl-dot.err{background:var(--danger)}
.tl-dot.warn{background:var(--warning)}
.tl-dot.info{background:var(--info)}
.tl-body{min-width:0;flex:1;display:flex;flex-wrap:wrap;gap:4px 10px;align-items:baseline}
.tl-kind{font-weight:600}
.tl-when{color:var(--muted);font-variant-numeric:tabular-nums;font-size:11px}
.tl-reason{color:var(--muted);font-size:11px;overflow-wrap:anywhere}
.sess-foot{display:flex;flex-wrap:wrap;gap:4px 12px;margin-top:8px;padding-top:8px;border-top:1px solid var(--line);color:var(--muted);font-size:11px}
.sess-running{border-color:var(--info);box-shadow:0 0 0 1px var(--info-soft)}
.sess-running .sess-card-head{background:var(--info-soft)}
.dot.pulse{animation:sessPulse 1.6s ease-in-out infinite}
@keyframes sessPulse{0%,100%{opacity:1}50%{opacity:.35}}
.tl-muted{color:var(--muted)}
.tl-live{color:var(--info);font-weight:600}
.fail-toolbar{display:flex;flex-wrap:wrap;align-items:center;gap:10px;margin-bottom:12px}
.fail-toolbar label{color:var(--muted);font-size:12px;display:inline-flex;align-items:center;gap:6px}
.filter-chip{padding:3px 10px;border:1px solid var(--control-border);border-radius:999px;font-size:11px;color:var(--muted);cursor:pointer}
.filter-chip.is-active{background:var(--accent-soft);border-color:var(--accent);color:var(--accent);font-weight:600}
/* Keep the mobile touch sizing after page-specific admin rules. */
@media (max-width:640px){
  .notice .btn,.btn,.btn.small,.btn.danger,.mini-btn{min-height:44px;min-width:44px;padding:8px 12px;font-size:14px}
  .input{min-height:44px;padding:8px 10px;font-size:14px}
  .log-tools .chk,.sched-inline,.gate-row label,label:has(> input[type=checkbox]),label:has(> input[type=radio]){min-height:44px;align-items:center}
  .kill{width:44px;height:44px}
  .menu button{min-height:44px;font-size:14px}
  .src-add .btn{width:100%}
  /* 列表体验新增的控件也跟上触屏尺寸：卡片详情按钮、加载更多、翻页按钮。 */
  .card-toggle{min-height:44px;padding:8px 14px;font-size:13px}
  .grid-more{min-height:44px;font-size:13px}
  .pager-btns .btn{min-width:44px;min-height:44px}
  /* F1(复验 PARTIAL)：日志页 #logSource 的选项文本(名称·大小·年龄)固有宽度
     可达 393px，在 390px 视口溢出横向滚动。此前 d18049c 只给 .src-add
     .input 收了 min-width:0，漏了 .log-tools 里的 label/select：flex 项的
     自动最小尺寸按 min-content 算，label/select 不能收缩就会把容器撑出
     视口。这里把收口补齐：label 与 select 都可收缩到容器内(select 文本
     由浏览器截断、下拉展开不受影响)，高度仍由上方 .input{min-height:44px}
     与 .chk 规则保证。放在本块( base .log-tools/.input 之后 )确保级联生效。 */
  .log-tools{min-width:0;max-width:100%}
  .log-tools label{min-width:0;max-width:100%}
  .log-tools label:has(> .input){flex:1 1 120px}
  #logs .log-tools label:has(> #logSource){flex:2 1 180px}
  .log-tools .input{min-width:0;max-width:100%;flex:1 1 auto}
  #logSource{min-width:0;max-width:100%;flex:1 1 auto}
}
/* 窄屏表格：一行一卡，列名来自 data-label。放在样式表末尾，确保盖掉
   前面 .tbl 的固定列宽与 nowrap。 */
@media (max-width:760px){
  table.tbl-stack{display:block;width:100%;min-width:0;border-collapse:collapse}
  table.tbl-stack thead{display:none}
  table.tbl-stack tbody{display:block}
  table.tbl-stack tr{display:block;margin:0 0 10px;padding:2px 0;border:1px solid var(--line);border-radius:var(--radius-control);background:var(--surface)}
  table.tbl-stack tr:last-child{margin-bottom:0}
  table.tbl-stack td{display:flex;align-items:baseline;justify-content:space-between;gap:12px;width:auto;max-width:none;padding:5px 12px;border:0;text-align:right;white-space:normal;overflow:visible;overflow-wrap:anywhere}
  table.tbl-stack td::before{content:attr(data-label);flex:0 0 auto;max-width:52%;color:var(--muted);font-size:12px;font-weight:500;text-align:left;white-space:normal}
  table.tbl-stack td:not([data-label])::before{display:none}
  table.tbl-stack td:not([data-label]){justify-content:flex-start;text-align:left}
  table.tbl-stack td[colspan]{display:block;text-align:left}
  table.tbl-stack td.cmd{font-size:12px;max-width:none;width:auto;white-space:normal}
  table.tbl-stack td.act{width:auto}
  table.tbl-stack .kill{width:44px;height:44px}
  table.tbl-stack .pager{display:block}
  .tbl-wrap:has(> table.tbl-stack){overflow:visible;border:0}
}
</style>
</head>
<body>
<div class="shell" id="shell">
  <aside class="sidebar" id="sidebar" aria-label="主导航">
    <a class="brand" href="#overview" aria-label="bridge dash 概览">
      <span class="brand-mark">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 18v-4.5a9.5 9.5 0 0 1 19 0V18"/><path d="M2.5 14.5h19"/><path d="M7 18v-3.5M17 18v-3.5"/><path d="M12 6.2v3.8"/></svg>
      </span>
      <span class="brand-name">bridge<small>dash</small></span>
    </a>
    <nav class="nav" aria-label="面板导航">
      <p class="nav-label">面板</p>
      <a class="nav-link is-active" data-sec="overview" href="#overview" aria-current="page">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 12h4l2.4-7 4.2 14 2.4-7H21"/></svg>
        <span>概览</span>
      </a>
      <a class="nav-link" data-sec="backends" href="#backends">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg>
        <span>后端</span>
      </a>
      <a class="nav-link" data-sec="relay" href="#relay" id="navRelay" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg>
        <span>Relay 域</span>
      </a>
      <a class="nav-link" data-sec="queue" href="#queue">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 6h13M8 12h13M8 18h13"/><path d="M3.5 6h.01M3.5 12h.01M3.5 18h.01"/></svg>
        <span>串行闸门</span>
      </a>
      <a class="nav-link" data-sec="sessions" href="#sessions" id="navSessions" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="12" r="2.5"/><circle cx="6" cy="18" r="2.5"/><path d="M8.5 6h4.5a3 3 0 0 1 3 3M15.5 12h-7a3 3 0 0 0-3 3"/></svg>
        <span>会话</span>
      </a>
      <a class="nav-link" data-sec="failures" href="#failures" id="navFailures" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7v6M12 16h.01"/></svg>
        <span>失败事件</span>
      </a>
      <a class="nav-link" data-sec="tasks" href="#tasks" id="navTasks">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 6h11M9 12h11M9 18h11"/><path d="m4 6 1 1 2-2M4 12l1 1 2-2M4 18l1 1 2-2"/></svg>
        <span>任务</span>
      </a>
      <a class="nav-link" data-sec="logs" href="#logs" id="navLogs" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 5h16M4 10h16M4 15h11M4 20h8"/></svg>
        <span>日志</span>
      </a>
      <a class="nav-link" data-sec="admin" href="#admin" id="navAdmin" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3 4 6v6c0 5 3.4 8.3 8 9 4.6-.7 8-4 8-9V6l-8-3z"/><path d="m9 12 2 2 4-4"/></svg>
        <span>管理</span>
      </a>
      <a class="nav-link" data-sec="settings" href="#settings" id="navSettings" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.01a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>
        <span>设置</span>
      </a>
      <a class="nav-link" data-sec="executor" href="#executor" id="navExecutor" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01M11 7.5h6M11 16.5h6"/></svg>
        <span>执行端安装</span>
      </a>
      <a class="nav-link" data-sec="agents" href="#agents" id="navAgents" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="8" width="16" height="11" rx="2"/><path d="M12 8V4M9 4h6M8 13h.01M16 13h.01"/></svg>
        <span>Agents</span>
      </a>
      <a class="nav-link" data-sec="creds" href="#creds" id="navCreds" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="10" width="16" height="10" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3M12 14v2"/></svg>
        <span>密钥库</span>
      </a>
    </nav>
    <div class="side-foot">
      <div class="side-health">
        <span class="dot" id="sideDot"></span>
        <span id="sideText">正在连接…</span>
      </div>
      <div class="side-meta">
        <span id="ver">bridge</span>
        <span>10s 刷新</span>
      </div>
    </div>
  </aside>
  <button class="side-toggle" id="sideToggle" type="button" aria-label="收起导航" aria-expanded="true" title="收起导航">
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m15 18-6-6 6-6"/></svg>
  </button>
  <div class="main">
    <header class="topbar">
      <button class="icon-btn burger" id="burger" type="button" aria-label="打开导航" aria-expanded="false" aria-controls="sidebar">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 7h16M4 12h16M4 17h16"/></svg>
      </button>
      <h1 id="pageTitle">概览</h1>
      <div class="topbar-meta"><span id="refreshAt" title="最近一次采集时间">—</span></div>
      <button class="icon-btn" id="refresh" type="button" aria-label="刷新" title="刷新">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 11a8 8 0 1 0-2.3 5.7"/><path d="M20 5v6h-6"/></svg>
      </button>
      <span class="topbar-divider" aria-hidden="true"></span>
      <div class="toolbar">
        <span class="badge badge-outline" id="health"><span class="dot"></span>连接中</span>
        <div class="theme-wrap">
          <button class="icon-btn" id="themeBtn" type="button" aria-label="外观" aria-haspopup="menu" aria-expanded="false" title="外观">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2.5" y="4" width="19" height="13" rx="2"/><path d="M8 21h8M12 17v4"/></svg>
          </button>
          <div class="menu" id="themeMenu" role="menu" aria-label="外观" hidden>
            <button type="button" role="menuitemradio" data-theme="system" aria-checked="true">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2.5" y="4" width="19" height="13" rx="2"/><path d="M8 21h8M12 17v4"/></svg>
              <span>跟随系统</span>
              <svg class="check" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m20 6-11 11-5-5"/></svg>
            </button>
            <button type="button" role="menuitemradio" data-theme="light" aria-checked="false">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>
              <span>浅色</span>
              <svg class="check" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m20 6-11 11-5-5"/></svg>
            </button>
            <button type="button" role="menuitemradio" data-theme="dark" aria-checked="false">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/></svg>
              <span>深色</span>
              <svg class="check" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m20 6-11 11-5-5"/></svg>
            </button>
          </div>
        </div>
      </div>
    </header>
    <main class="content" id="content">
      <div class="notice danger" id="notice" role="status" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/><path d="M12 9v4M12 17h.01"/></svg>
        <span class="grow" id="noticeText"></span>
        <button class="btn" id="noticeRetry" type="button">重试</button>
      </div>
      <section class="view" id="overview">
        <section class="status-panel" aria-label="运行概览">
          <div class="avail">
            <div class="avail-top">
              <span class="avail-label">在线后端</span>
              <span class="avail-frac" id="avail"><strong>—</strong><span>/ —</span></span>
            </div>
            <div class="segbar" id="segbar" aria-hidden="true"><i class="none"></i></div>
            <p id="sub">正在加载…</p>
          </div>
          <div class="fact" id="factJobs">
            <span class="fact-label">任务槽</span>
            <strong id="fJobs">—</strong>
            <span class="sub" id="fJobsSub">等待数据</span>
          </div>
          <div class="fact" id="factSess">
            <span class="fact-label">会话</span>
            <strong id="fSess">—</strong>
            <span class="sub" id="fSessSub">等待数据</span>
          </div>
          <div class="fact" id="factMem">
            <span class="fact-label">主机内存</span>
            <strong id="fMem">—</strong>
            <span class="sub" id="fMemSub">等待画像</span>
          </div>
          <div class="fact" id="factLoad">
            <span class="fact-label">主机负载</span>
            <strong id="fLoad">—</strong>
            <span class="sub" id="fLoadSub">等待画像</span>
          </div>
          <div class="fact" id="factSched" hidden>
            <span class="fact-label">本地预算</span>
            <strong id="fSched">—</strong>
            <span class="sub" id="fSchedSub">调度未启用</span>
          </div>
          <div class="pool-split" id="poolSplit" aria-label="按池拆分（任务槽与会话）" hidden></div>
          <div class="recon" id="sessionRecon" aria-label="会话三源对账" hidden></div>
        </section>
      </section>
      <section class="view" id="backends">
        <div class="section-bar">
          <span id="bksub">正在加载后端…</span>
          <span>按优先级排序</span>
        </div>
        <div class="section-bar device-bar" id="deviceBar" hidden>
          <button class="btn primary small" id="addDevice" type="button">添加设备</button>
          <button class="btn small" id="enrollList" type="button">注册码</button>
          <label><input type="checkbox" id="showHidden"> 显示已隐藏 (<span id="hiddenCount">0</span>)</label>
        </div>
        <div id="registryInfo" class="reg-strip" hidden></div>
        <div class="grid" id="grid">
          <div class="empty-state">
            <span class="spinner" aria-hidden="true"></span>
            <strong>正在加载</strong>
            <p>连接面板采集数据…</p>
          </div>
        </div>
        <div id="offlineBox"></div>
      </section>
      <section class="view" id="relay" hidden>
        <div class="section-bar"><h2>Relay 域</h2><span id="relaysub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>注册域</h2><p>停用会拒绝新注册并断开该域已挂载的执行端；注册端点保留用于健康检查。</p></div></div>
          <div class="panel-body" id="relayGroups"></div>
        </div>
      </section>
      <section class="view" id="queue"><div id="qbox"></div><div id="ledgerbox"></div></section>
      <section class="view" id="sessions" hidden>
        <div class="section-bar"><h2>会话生命周期</h2><span id="sesssub"></span></div>
        <div class="fail-toolbar" style="margin-top:12px">
          <label>状态</label>
          <button class="filter-chip is-active" data-sess-filter="all" type="button">全部</button>
          <button class="filter-chip" data-sess-filter="failed" type="button">失败</button>
          <button class="filter-chip" data-sess-filter="fallback" type="button">回落本地</button>
          <button class="filter-chip" data-sess-filter="running" type="button">运行中</button>
          <button class="filter-chip" data-sess-filter="lost" type="button">失联</button>
          <label>数量 <select id="sessN" class="input"><option value="50">50</option><option value="100" selected>100</option><option value="200">200</option></select></label>
          <button class="btn small" id="sessReload" type="button">刷新</button>
        </div>
        <div class="place-bar" id="placeBar" hidden>
          <div class="place-hint">拖拽会话卡片到目标后端，决定它<strong>下一次接续/新建</strong>时在哪里运行；拖到"默认"清除规则。
            <span>正在运行的进程不会被迁移。</span> 卡片带 <span class="pin-badge">放置</span> 表示已有规则。
            <strong>本地</strong> 表示固定在本机运行、绝不分流。</div>
          <div class="place-targets" id="placeTargets"></div>
        </div>
        <div class="sess-grid" id="sessGrid"><div class="empty-state"><span class="spinner"></span><strong>加载会话…</strong></div></div>
      </section>
      <section class="view share-full" id="share" hidden>
        <div class="section-bar"><h2>分享会话</h2><span id="sharesub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-body" id="shareBox"><div class="empty-state"><strong>尚未选择会话</strong><p>在会话卡片上点「分享」后，这里会显示全宽预览并可下载 bundle。</p></div></div>
        </div>
      </section>
      <section class="view" id="failures" hidden>
        <div class="section-bar"><h2>失败事件</h2><span id="failsub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-body">
            <div class="fail-toolbar">
              <label>类型</label>
              <button class="filter-chip is-active" data-fail-filter="all" type="button">全部</button>
              <button class="filter-chip" data-fail-filter="END" type="button">命令失败</button>
              <button class="filter-chip" data-fail-filter="DISCONNECT" type="button">断连</button>
              <button class="filter-chip" data-fail-filter="FALLBACK" type="button">回落本地</button>
              <label>数量 <select id="failN" class="input"><option value="50">50</option><option value="100" selected>100</option><option value="200">200</option></select></label>
              <button class="btn small" id="failReload" type="button">刷新</button>
            </div>
            <div id="failList" class="qlist"></div>
          </div>
        </div>
      </section>
      <section class="view" id="tasks">
        <div class="section-bar"><h2>任务历史</h2><span id="tasksub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-body">
            <div class="fail-toolbar">
              <span class="tl-muted">bridge exec / acp-remote 的 trace 级记录（不含完整 argv/环境变量）</span>
              <button class="btn small" id="taskReload" type="button">刷新</button>
            </div>
            <div id="taskList" class="qlist"><div class="tl-muted">加载任务…</div></div>
          </div>
        </div>
      </section>
      <section class="view" id="logs" hidden>
        <div class="section-bar"><h2>日志</h2><span id="logsub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-body">
            <div class="log-tools">
              <label>来源 <select id="logSource" class="input"></select></label>
              <label>行数 <select id="logLines" class="input">
                <option value="100">100</option><option value="200" selected>200</option>
                <option value="500">500</option><option value="1000">1000</option>
              </select></label>
              <label class="chk"><input type="checkbox" id="logAuto"> 自动刷新</label>
              <button class="btn" id="logReload" type="button">刷新</button>
            </div>
            <div class="log-tools" aria-label="日志过滤">
              <label>provider <select id="logFProvider" class="input"><option value="">全部</option></select></label>
              <label>backend <select id="logFBackend" class="input"><option value="">全部</option></select></label>
              <label>event <select id="logFEvent" class="input"><option value="">全部</option></select></label>
              <label>level <select id="logFLevel" class="input"><option value="">全部</option></select></label>
            </div>
            <div class="log-meta" id="logMeta"></div>
            <div id="logEvents"></div>
            <pre class="log-view" id="logView">选择日志源以查看内容…</pre>
            <div id="logSourcesAdmin" hidden class="log-sources-admin"></div>
          </div>
        </div>
      </section>
      <section class="view" id="admin" hidden>
        <div class="section-bar"><h2>管理</h2><span id="adminsub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>管理员账号</h2><p>admin 可写 · viewer 只读</p></div></div>
          <div class="panel-body" id="adminUsers"></div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>审计日志</h2><p>写操作留痕</p></div>
            <button class="btn" id="auditReload" type="button">刷新</button>
          </div>
          <div class="panel-body" id="adminAudit"></div>
        </div>
      </section>
      <section class="view" id="settings" hidden>
        <div class="section-bar"><h2>设置</h2><span id="settingssub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>分流策略</h2><p>新会话立即生效；运行中的会话不迁移</p></div>
            <button class="btn primary" id="rtSave" type="button">保存分流策略</button>
          </div>
          <div class="panel-body">
            <div class="log-tools">
              <span style="font-weight:600">派发方案</span>
              <label class="chk"><input type="radio" name="rtScheme" value="priority" checked> 执行器优先</label>
              <label class="chk"><input type="radio" name="rtScheme" value="balance"> 负载均衡</label>
            </div>
            <div id="rtExecList"></div>
            <div class="log-tools" id="rtMetricBox">
              <span style="font-weight:600">均衡口径</span>
              <label class="chk"><input type="radio" name="rtMetric" value="score" checked> score（余量/负载综合分）</label>
              <label class="chk"><input type="radio" name="rtMetric" value="sessions"> sessions（最少会话数）</label>
              <label class="chk"><input type="radio" name="rtMetric" value="load"> load（最低每核负载）</label>
            </div>
            <div class="log-tools">
              <label>等待上限（秒） <input id="rtAffinityWait" class="input" type="number" min="0" step="1" value="0" /></label>
              <label class="chk"><input type="checkbox" id="rtFailover"> 恢复时亲和后端离线立即换端</label>
            </div>
            <div class="notice" id="rtNotice"></div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>后端</h2><p>列表只读；顶层负载门是 preflight 硬门 <span id="rtMaxLoadHint" class="mono"></span></p></div></div>
          <div class="panel-body">
            <div class="log-tools">
              <label>负载门 max_load_per_cpu <input id="rtMaxLoad" class="input" type="number" min="0.1" step="0.1" value="1" /></label>
              <button class="btn primary" id="rtMaxLoadSave" type="button">保存负载门</button>
            </div>
            <div class="notice">preflight 的硬门槛：执行端 Load1 &gt; CPU × 该值即拒收（与内存/槽位无关）。2026-11-24 实测：2 核临时执行端、缺省 1.0 时线就是 Load1 &gt; 2.0，负载在 2.0 上下抖动时新会话一会儿能上一会儿被拒。注意 sched.json 里 remote 与临时执行端两段的 max_load_per_cpu 是另一套（只供 sched manager 用），改那里不影响 preflight；均衡打分也绕不过这道门。</div>
            <div class="tbl-wrap"><table class="tbl"><thead><tr><th>后端</th><th>地址</th><th>优先级</th><th>并发</th><th>状态</th><th>密钥</th></tr></thead><tbody id="stBackends"></tbody></table></div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>负载门总览</h2><p>三处 max_load_per_cpu 同名不同职；下面的值都来自磁盘当前生效配置</p></div></div>
          <div class="panel-body"><div id="stGates"></div>
            <div class="notice">backends.json 顶层管 preflight 拒收（Load1 &gt; CPU × 阈值）；sched.json 的 remote/临时执行端两段只管调度器准入，改它们不会放开或收紧 preflight。均衡打分也绕不过 preflight 硬门。</div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>调度策略</h2><p>local / remote / affinity / 临时执行端 / reap 全部可编辑；未修改的字段保存时保留磁盘原值</p></div>
            <button class="btn primary" id="schedSave" type="button">保存调度策略</button>
          </div>
          <div class="panel-body">
            <div class="sched-grid">
              <label>调度模式
                <select id="scMode" class="input"><option value="off">off（旧行为）</option><option value="observe">observe（只记录）</option><option value="enforce">enforce（执行）</option></select>
              </label>
            </div>
            <div class="sched-group"><h3>远程执行端（sched manager 准入）</h3>
              <div class="notice" id="scRemoteHint"></div>
              <div class="sched-grid">
                <label>max_load_per_cpu <input id="scRemoteMaxLoad" class="input" type="number" min="0.1" step="0.1"></label>
                <label>mem_reserve_mb <input id="scRemoteMemReserve" class="input" type="number" min="0" step="1"></label>
                <label>safety <input id="scRemoteSafety" class="input" type="number" min="1" step="0.1"></label>
                <label>queue_wait_s <input id="scRemoteQueueWait" class="input" type="number" min="0" step="1"></label>
              </div>
              <label style="color:var(--muted);font-size:12px">est_mb（按 agent 的远端内存预算，JSON 对象） <textarea id="scRemoteEst" class="input" spellcheck="false"></textarea></label>
            </div>
            <div class="sched-group"><h3>临时执行端策略段（独立的更保守准入）</h3>
              <div class="notice" id="scLeasedHint"></div>
              <div class="sched-grid">
                <label>max_load_per_cpu <input id="scLeasedMaxLoad" class="input" type="number" min="0.1" step="0.1"></label>
                <label>enabled <span class="sched-inline"><input id="scLeasedEnabled" type="checkbox"> 启用</span></label>
                <label>require_lease <span class="sched-inline"><input id="scLeasedRequireLease" type="checkbox"> 必须有效租约</span></label>
                <label>drain_before_s <input id="scLeasedDrain" class="input" type="number" min="0" step="1"></label>
                <label>min_remaining_s <input id="scLeasedMinRemaining" class="input" type="number" min="0" step="1"></label>
                <label>reserve_slots <input id="scLeasedReserveSlots" class="input" type="number" step="1"></label>
                <label>max_mem_used_pct <input id="scLeasedMaxMem" class="input" type="number" min="0" step="1"></label>
                <label>failure_threshold <input id="scLeasedFailThreshold" class="input" type="number" min="1" step="1"></label>
                <label>failure_cooldown_s <input id="scLeasedCoolS" class="input" type="number" min="0" step="1"></label>
                <label>rotation_lead_s <input id="scLeasedRotationLead" class="input" type="number" min="0" step="1"></label>
                <label>affinity_scope <select id="scLeasedAffinityScope" class="input"><option value="lease">lease（租约换代即遗忘）</option><option value="backend">backend（只看后端名）</option></select></label>
                <label>prefer_stable <span class="sched-inline"><input id="scLeasedPreferStable" type="checkbox"> 常驻执行端优先</span></label>
              </div>
            </div>
            <div class="sched-group"><h3>本地预算（local）</h3>
              <div class="sched-grid">
                <label>cgroup <input id="scLocalCgroup" class="input" type="text" placeholder="留空=自动探测"></label>
                <label>mem_reserve_mb <input id="scLocalMemReserve" class="input" type="number" min="0" step="1"></label>
                <label>safety_mb <input id="scLocalSafetyMB" class="input" type="number" min="0" step="1"></label>
                <label>max_local_cli <input id="scLocalMaxCLI" class="input" type="number" min="0" step="1"></label>
                <label>max_local_adapters（已废弃，兼容用） <input id="scLocalMaxAdapters" class="input" type="number" min="0" step="1"></label>
                <label>pressure_full_limit <input id="scLocalPressure" class="input" type="number" min="0" step="0.1"></label>
                <label>resume_cost_mb <input id="scLocalResumeCost" class="input" type="number" min="0" step="1"></label>
                <label>resume_safety_mb <input id="scLocalResumeSafety" class="input" type="number" min="0" step="1"></label>
                <label>overflow_no_executor <span class="sched-inline"><input id="scLocalOverflow" type="checkbox"> 无执行端可溢出本地</span></label>
                <label>pin_overflow_max <span class="sched-inline"><input id="scLocalPinOverflow" type="checkbox"> pin:local 允许越名额</span></label>
              </div>
              <label style="color:var(--muted);font-size:12px">agent_cost_mb（JSON 对象） <textarea id="scLocalAgentCost" class="input" spellcheck="false"></textarea></label>
              <label style="color:var(--muted);font-size:12px">adapter_cost_mb（JSON 对象） <textarea id="scLocalAdapterCost" class="input" spellcheck="false"></textarea></label>
            </div>
            <div class="sched-group"><h3>会话亲和（affinity）</h3>
              <div class="sched-grid">
                <label>enabled <span class="sched-inline"><input id="scAffEnabled" type="checkbox"> 启用</span></label>
                <label>ttl_hours <input id="scAffTTL" class="input" type="number" min="0" step="1"></label>
                <label>max_entries <input id="scAffMaxEntries" class="input" type="number" min="0" step="1"></label>
                <label>wait_s <input id="scAffWait" class="input" type="number" min="0" step="1"></label>
                <label>strict <span class="sched-inline"><input id="scAffStrict" type="checkbox"> 严格（不悄悄换端）</span></label>
              </div>
            </div>
            <div class="sched-group"><h3>残留回收（reap）</h3>
              <div class="sched-grid">
                <label>enabled <span class="sched-inline"><input id="scReapEnabled" type="checkbox"> 启用</span></label>
                <label>dry_run <span class="sched-inline"><input id="scReapDryRun" type="checkbox"> 只观察</span></label>
                <label>min_age_s <input id="scReapMinAge" class="input" type="number" min="300" step="1"></label>
                <label>keep_newest <input id="scReapKeepNewest" class="input" type="number" min="0" step="1"></label>
                <label>scope <select id="scReapScope" class="input"><option value="wrapper">wrapper</option><option value="tree">tree</option></select></label>
                <label>sigkill <span class="sched-inline"><input id="scReapSigkill" type="checkbox"> 超时 SIGKILL</span></label>
                <label>max_kills <input id="scReapMaxKills" class="input" type="number" min="0" step="1"></label>
                <label>grace_s <input id="scReapGrace" class="input" type="number" min="0" step="1"></label>
                <label>disconnect_zombies <span class="sched-inline"><input id="scReapZombie" type="checkbox"> 断连僵尸 acp-conn</span></label>
                <label>zombie_min_age_s <input id="scReapZombieAge" class="input" type="number" min="0" step="1"></label>
                <label>disconnect_queued <span class="sched-inline"><input id="scReapQueued" type="checkbox"> 排队超时断连</span></label>
                <label>queued_timeout_s <input id="scReapQueuedTimeout" class="input" type="number" min="120" step="1"></label>
                <label>remote_queued_timeout_s <input id="scReapRemoteQueuedTimeout" class="input" type="number" min="300" step="1"></label>
              </div>
            </div>
            <div class="sched-group"><h3>Agent 默认落点（agents，JSON 对象）</h3>
              <textarea id="scAgents" class="input" spellcheck="false"></textarea>
              <div class="notice">保存走 save_sched 的既有校验链；表单没覆盖到的字段（如未来新增字段）保持磁盘原值。保存后本实例立即生效，另一个 dash 实例会在 2s 内自动同步。</div>
            </div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>调度摘要</h2><p id="stPaths"></p></div></div>
          <div class="panel-body"><pre class="log-view" id="stSched">加载中…</pre></div>
        </div>
      </section>
      <section class="view" id="executor" hidden>
        <div class="section-bar"><h2>执行端安装</h2><span id="execsub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head">
            <div><h2>Profile</h2><p class="mono" id="execPath"></p></div>
            <div class="log-tools"><span class="exec-tag" id="execState"></span><button class="btn primary" id="execSave" type="button">保存</button></div>
          </div>
          <div class="panel-body">
            <div class="exec-grid">
              <div class="notice" id="execStatus"></div>
              <label style="display:flex;flex-direction:column;gap:3px;color:var(--muted);font-size:12px">default_profile
                <select id="execDefault" class="input"></select>
              </label>
              <div class="exec-profiles" id="execProfiles"></div>
              <div class="exec-import" style="grid-template-columns:minmax(0,1fr) 180px auto">
                <label>新建 profile<input id="execNewName" class="input" placeholder="name" autocomplete="off"></label>
                <label>复制自<select id="execCopyFrom" class="input"></select></label>
                <button class="btn" id="execCreate" type="button">新建 / 复制</button>
              </div>
              <div class="notice" id="execNotice"></div>
            </div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>Agents</h2></div></div>
          <div class="panel-body"><div class="exec-units" id="execAgents"></div></div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>MCP</h2></div></div>
          <div class="panel-body"><div class="exec-units" id="execMCP"></div></div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>Skills</h2></div></div>
          <div class="panel-body"><div class="exec-units" id="execSkills"></div></div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>导入</h2><p>https 直链（server.json / SKILL.md / manifest）或 git 仓库地址</p></div></div>
          <div class="panel-body">
            <div class="exec-import">
              <label>类型<select id="execImportKind" class="input"><option value="auto">自动</option><option value="agents">agent</option><option value="mcp">mcp</option><option value="skills">skill</option></select></label>
              <label>安装地址<input id="execImportURL" class="input" placeholder="https://…" autocomplete="off" spellcheck="false"></label>
              <button class="btn primary" id="execImportBtn" type="button">导入</button>
            </div>
            <div class="notice" id="execImportNotice"></div>
          </div>
        </div>
        <div class="notice" id="execApply" style="margin-top:12px"></div>
      </section>
      <section class="view" id="agents" hidden>
        <div class="section-bar"><h2>Agents</h2><span id="agentssub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>Remote agent 驱动</h2><p>manifest 期望态 · codeg 注册态 · 本地/远端安装态 · 冒烟结果。操作写入意向队列，由 <code>bridge agent reconcile</code> 消费执行（面板不直接调 codeg API）。</p></div>
            <button class="btn" id="agentsReload" type="button">刷新</button>
          </div>
          <div class="panel-body">
            <div class="tbl-wrap"><table class="tbl"><thead>
              <tr><th>Agent</th><th>常驻</th><th>注册态</th><th>安装态</th><th>远端</th><th>Pin</th><th>最近使用</th><th>冒烟</th><th>认证</th><th>操作</th></tr>
            </thead><tbody id="agentsRows"><tr><td colspan="10" class="tl-muted">加载中…</td></tr></tbody></table></div>
            <p class="tl-muted" id="agentsPaths" style="margin-top:8px"></p>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>操作队列</h2><p>agent-ops.jsonl（最近 50 条；pending 等待 reconcile 消费）</p></div></div>
          <div class="panel-body"><div id="agentsOps" class="qlist"><div class="tl-muted">暂无操作</div></div></div>
        </div>
      </section>
      <section class="view" id="creds" hidden>
        <div class="section-bar"><h2>密钥库</h2><span id="credssub"></span></div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>导入 / 更新凭据</h2><p>值只在此处一次性粘贴或从文件读入（浏览器本地读，不发第二个请求）；提交后输入框立即清空，永不回显。落盘为 AES-256-GCM 密文，lane 只拿能力令牌。</p></div>
            <div style="display:flex;gap:8px">
              <button class="btn primary" id="credManifestBtn" type="button" hidden>创建 GitHub App</button>
              <button class="btn" id="credsReload" type="button">刷新</button>
            </div>
          </div>
          <div class="panel-body">
            <div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:10px">
              <label>名称<input class="input" id="credName" placeholder="git/github、ai/gptload 或 api/foo"></label>
              <label>类型<select class="input" id="credKind"><option value="git">git</option><option value="ai">ai</option><option value="api">api</option><option value="site">site（仅存储）</option></select></label>
              <label>用户名 / 账号<input class="input" id="credUser" placeholder="x-access-token"></label>
              <label>上游<select class="input" id="credUpstreamMode"><option value="auto">按类型默认</option><option value="custom">自定义</option></select></label>
              <label>上游地址<input class="input" id="credUpstream" placeholder="https://api.openai.com 或 https://github.com"></label>
              <label>ops（逗号）<input class="input" id="credOps" placeholder="fetch,push / POST / chat"></label>
              <label>repos / hosts<input class="input" id="credScope" placeholder="owner/repo* 或 api.openai.com/v1"></label>
              <label>refs（git）<input class="input" id="credRefs" placeholder="refs/heads/fix/*, refs/heads/feat/*"></label>
              <label>models（ai，必填）<input class="input" id="credModels" placeholder="gpt-4o* 或 *"></label>
              <label>过期<input class="input" id="credExpires" placeholder="90d 或 2027-03-01T00:00:00Z"></label>
              <label>轮换提醒（天）<input class="input" id="credRotateDays" placeholder="90"></label>
            </div>
            <label style="display:block;margin-top:10px">凭据值（只提交一次）
              <textarea class="input" id="credSecret" rows="2" autocomplete="off" spellcheck="false" placeholder="粘贴 token / 密码，或选择文件"></textarea>
            </label>
            <input type="file" id="credFile" style="display:none">
            <div class="row" style="margin-top:10px;gap:8px;flex-wrap:wrap">
              <button class="btn primary" id="credImportBtn" type="button">导入</button>
              <button class="btn" id="credUpdateBtn" type="button">更新</button>
              <button class="btn" id="credRotateBtn" type="button">轮换</button>
              <button class="btn" id="credPickFile" type="button">从文件读入</button>
              <button class="btn" id="credClear" type="button">清空</button>
            </div>
            <div class="notice" id="credNotice"></div>
          </div>
        </div>
        <div class="panel" style="margin-top:12px">
          <div class="panel-head"><div><h2>已入库条目</h2><p>只有元数据：名称、类型、策略、版本、使用计数、轮换期限。任何视图都不含凭据值与值指纹。provider key 录入后可在 pi 配置中用 cred://ai/<名称> 引用（启动时注入、不落盘）。</p></div></div>
          <div class="panel-body">
            <div class="tbl-wrap"><table class="tbl"><thead>
              <tr><th>名称</th><th>类型</th><th>版本</th><th>状态</th><th>使用</th><th>过期</th><th>策略</th><th>操作</th></tr>
            </thead><tbody id="credsRows"><tr><td colspan="8" class="tl-muted">未加载</td></tr></tbody></table></div>
            <p class="tl-muted" id="credsPaths" style="margin-top:8px"></p>
          </div>
        </div>
      </section>
      <footer class="foot" id="foot">
        <span>bridge dash</span>
        <span>正在建立连接…</span>
      </footer>
    </main>
  </div>
</div>
<div class="scrim" id="scrim" aria-hidden="true"></div>
<div class="modal" id="modal" hidden>
  <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="mTitle">
    <div class="dialog-head">
      <h3 id="mTitle">终止进程</h3>
      <button class="icon-btn" id="mClose" type="button" aria-label="关闭">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"/></svg>
      </button>
    </div>
    <div class="dialog-body" id="mBody"></div>
    <div class="dialog-foot">
      <button class="btn" id="mCancel" type="button">取消</button>
      <button class="btn danger" id="mOk" type="button">终止进程</button>
    </div>
  </div>
</div>
<div class="modal" id="devModal" hidden>
  <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="devTitle">
    <div class="dialog-head">
      <h3 id="devTitle">添加设备</h3>
      <button class="icon-btn" id="devClose" type="button" aria-label="关闭">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"/></svg>
      </button>
    </div>
    <div class="dialog-body" id="devBody"></div>
    <div class="dialog-foot">
      <button class="btn" id="devCancel" type="button">取消</button>
      <button class="btn primary" id="devOk" type="button">生成注册码</button>
    </div>
  </div>
</div>
<div class="toast" id="toast" role="status" aria-live="polite"></div>
<script>
(function(){
  'use strict';
  var IC={
    alert:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/><path d="M12 9v4M12 17h.01"/></svg>',
    check:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m20 6-11 11-5-5"/></svg>',
    chevD:'<svg class="chev" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>',
    chevL:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m15 18-6-6 6-6"/></svg>',
    chevR:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m9 18 6-6-6-6"/></svg>',
    power:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3v9"/><path d="M18.4 6.6a9 9 0 1 1-12.8 0"/></svg>',
    monitor:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2.5" y="4" width="19" height="13" rx="2"/><path d="M8 21h8M12 17v4"/></svg>',
    sun:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>',
    moon:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/></svg>',
    server:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg>'
  };
  var $=function(s){return document.querySelector(s)};
  var esc=function(v){
    return String(v==null?'':v).replace(/[&<>"']/g,function(c){
      return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c];
    });
  };
  var clamp=function(v,lo,hi){v=Number(v)||0;return Math.max(lo,Math.min(hi,v))};
  var dur=function(s){
    s=Math.max(0,Math.round(Number(s)||0));
    if(s<60) return s+'s';
    if(s<3600) return Math.floor(s/60)+'m';
    if(s<86400) return Math.floor(s/3600)+'h '+Math.floor((s%3600)/60)+'m';
    return Math.floor(s/86400)+'d '+Math.floor((s%86400)/3600)+'h';
  };
  var rate=function(v){
    v=Math.max(0,Number(v)||0);
    var u=['B','KB','MB','GB'],i=0;
    while(v>=1024&&i<3){v/=1024;i++}
    return (i?v.toFixed(1):Math.round(v))+' '+u[i]+'/s';
  };
  var fmtTime=function(ts){
    if(!ts) return '—';
    try{return new Date(ts*1000).toLocaleTimeString('zh-CN',{hour12:false})}catch(e){return '—'}
  };
  var fmtBytes=function(v){
    v=Math.max(0,Number(v)||0);
    var u=['B','KB','MB','GB'],i=0;
    while(v>=1024&&i<3){v/=1024;i++}
    return (i?v.toFixed(1):Math.round(v))+' '+u[i];
  };
  var fmtAge=function(s){
    s=Number(s);
    if(!isFinite(s)||s<0) return '—';
    if(s<60) return Math.round(s)+'s 前';
    if(s<3600) return Math.round(s/60)+'m 前';
    if(s<86400) return Math.round(s/3600)+'h 前';
    return Math.round(s/86400)+'d 前';
  };
  var tone=function(p){return p>=90?'bad':p>=75?'warn':''};
  var badge=function(text,t,name){
    return '<span class="badge badge-xs '+(t||'badge-outline')+'">'+(name?'<span class="dot"></span>':'')+esc(text)+'</span>';
  };

  var root=document.documentElement;
  var shell=$('#shell'), content=$('#content'), grid=$('#grid'), qbox=$('#qbox'), offlineBox=$('#offlineBox');
  var pageTitle=$('#pageTitle'), health=$('#health'), refreshAt=$('#refreshAt');
  var sub=$('#sub'), avail=$('#avail'), segbar=$('#segbar');
  var sideDot=$('#sideDot'), sideText=$('#sideText'), ver=$('#ver'), foot=$('#foot');
  var notice=$('#notice'), noticeText=$('#noticeText'), toastEl=$('#toast');
  var modal=$('#modal'), mBody=$('#mBody'), mOk=$('#mOk'), mCancel=$('#mCancel'), mClose=$('#mClose');
  var devModal=$('#devModal');
  var burger=$('#burger'), scrim=$('#scrim'), sidebar=$('#sidebar');
  var sections=Array.prototype.slice.call(document.querySelectorAll('section.view'));
  var names={overview:'概览',backends:'后端',relay:'Relay 域',queue:'串行闸门',sessions:'会话',share:'分享会话',failures:'失败事件',tasks:'任务',logs:'日志',admin:'管理',settings:'设置',agents:'Agents',executor:'执行端安装'};
  var ME={user:'',role:'',is_admin:false,admin_on:false,logs_on:false,sessions_on:false,placement_on:false,relay_on:false,settings_on:false,executor_on:false};
  var PINS={};
  var sectionsReady=false;

  function setFact(id,val,text,t){
    var dd=$('#f'+id), ss=$('#f'+id+'Sub'), f=$('#fact'+id);
    dd.textContent=val;
    ss.textContent=text;
    f.className='fact'+(t?' is-'+t:'');
  }

  function patch(el,html){
    if(el.__h===html) return;
    var open={},scrolls={};
    el.querySelectorAll('details[data-k]').forEach(function(d){open[d.dataset.k]=d.open});
    el.querySelectorAll('[data-keepscroll]').forEach(function(n,i){scrolls[i]=n.scrollLeft});
    var focused=null;
    if(el.contains(document.activeElement)&&document.activeElement!==el){
      focused=document.activeElement.dataset.k||null;
    }
    el.innerHTML=html;
    el.__h=html;
    el.querySelectorAll('details[data-k]').forEach(function(d){
      if(open[d.dataset.k]!==undefined) d.open=open[d.dataset.k];
      else if(d.hasAttribute('data-open')) d.open=true;
    });
    el.querySelectorAll('[data-keepscroll]').forEach(function(n,i){if(scrolls[i]!=null) n.scrollLeft=scrolls[i]});
    if(focused){
      var again=el.querySelector('[data-k="'+focused+'"]');
      if(again) again.focus();
    }
  }

  // ---------- 按需渲染：分页 / 可见窗口 ----------
  // 长列表（任务历史…）不再一次性把全部行列写进 DOM：页码和
  // 每一步的切片只在这里算，渲染时只输出当前页；翻页走事件委托，与
  // 10s 自动刷新互不干扰（刷新不会把用户踢回第一页）。
  var LAZY={}, RERENDER={};
  function lazyState(key,per){
    var st=LAZY[key]||(LAZY[key]={page:0,per:per||10});
    if(per) st.per=per;
    return st;
  }
  function pageSlice(key,items,per){
    var st=lazyState(key,per);
    var pages=Math.max(1,Math.ceil(items.length/st.per));
    if(st.page>pages-1) st.page=pages-1;
    if(st.page<0) st.page=0;
    var start=st.page*st.per;
    return {page:st.page,pages:pages,per:st.per,start:start,total:items.length,
      items:items.slice(start,start+st.per)};
  }
  function pagerHtml(key,pg,unit){
    var info='共 '+pg.total+' '+(unit||'条')+' · 第 '+(pg.page+1)+'/'+pg.pages+' 页';
    if(pg.pages<2) return '<div class="pager"><span class="pager-info">'+esc(info)+'</span></div>';
    return '<div class="pager"><span class="pager-info">'+esc(info)+'</span><span class="pager-btns">'+
      '<button class="btn small" type="button" data-page="'+esc(key)+'" data-d="-1"'+(pg.page<1?' disabled':'')+' aria-label="上一页" title="上一页">'+IC.chevL+'</button>'+
      '<button class="btn small" type="button" data-page="'+esc(key)+'" data-d="1"'+(pg.page>=pg.pages-1?' disabled':'')+' aria-label="下一页" title="下一页">'+IC.chevR+'</button>'+
      '</span></div>';
  }
  document.addEventListener('click',function(e){
    var b=e.target.closest('[data-page]');
    if(!b||b.disabled) return;
    var key=b.getAttribute('data-page'), st=LAZY[key];
    if(!st) return;
    e.preventDefault();
    st.page=Math.max(0,st.page+(Number(b.getAttribute('data-d'))||0));
    if(RERENDER[key]) RERENDER[key]();
  });

  // ---------- 窄屏表格叠行 ----------
  // 宽屏仍然是真表格；≤760px 时 CSS 把每行变成一张小卡片，列名取 td 上的
  // data-label。这里从一个表头把列名写进每个单元格，静态表（设置页后端表、
  // agents 表）也不用改各自的构造器。
  function decorateTables(root){
    var host=root||document;
    var tables=host.querySelectorAll('.content table, table');
    for(var i=0;i<tables.length;i++){
      var t=tables[i];
      var heads=t.querySelectorAll('thead th');
      if(!heads.length) continue;
      if(!t.classList.contains('tbl-stack')) t.classList.add('tbl-stack');
      var labels=[];
      for(var h=0;h<heads.length;h++) labels.push((heads[h].textContent||'').trim());
      var trs=t.querySelectorAll('tbody tr');
      for(var r=0;r<trs.length;r++){
        var tds=trs[r].children;
        for(var c=0;c<tds.length;c++){
          var td=tds[c];
          if(td.tagName!=='TD'||td.hasAttribute('data-label')) continue;
          if(!labels[c]) continue;
          td.setAttribute('data-label',labels[c]);
        }
      }
    }
  }

  function meter(label,value,pct,t){
    return '<div class="meter"><div class="meter-top"><span>'+esc(label)+'</span><b>'+esc(value)+'</b></div>'+
      '<div class="track"><i class="'+(t||'')+'" style="width:'+clamp(pct,0,100).toFixed(1)+'%"></i></div></div>';
  }

  function spark(b,cores){
    var h=(b.history||[]).filter(function(p){return p&&typeof p.mem==='number'});
    if(h.length<2) return '<div class="chart-empty">趋势采集中…</div>';
    var W=320,H=80,P=3;
    var maxL=Math.max.apply(null,[1,cores||1].concat(h.map(function(p){return Number(p.load)||0})));
    var mem=[],load=[];
    h.forEach(function(p,i){
      var x=i*(W/(h.length-1));
      mem.push(x.toFixed(1)+','+(H-P-(clamp(p.mem,0,100)/100)*(H-2*P)).toFixed(1));
      load.push(x.toFixed(1)+','+(H-P-(Math.max(0,Number(p.load)||0)/maxL)*(H-2*P)).toFixed(1));
    });
    var area='0,'+H+' '+mem.join(' ')+' '+W+','+H;
    var id='sg-'+String(b.name).replace(/[^a-zA-Z0-9_-]/g,'');
    var last=h[h.length-1];
    return '<svg viewBox="0 0 '+W+' '+H+'" preserveAspectRatio="none" role="img" aria-label="内存与负载趋势">'+
      '<defs><linearGradient id="'+id+'" x1="0" y1="0" x2="0" y2="1">'+
      '<stop offset="0%" style="stop-color:var(--accent);stop-opacity:.16"/>'+
      '<stop offset="100%" style="stop-color:var(--accent);stop-opacity:0"/>'+
      '</linearGradient></defs>'+
      '<line x1="0" y1="'+(H-P)+'" x2="'+W+'" y2="'+(H-P)+'" style="stroke:var(--line)" stroke-width="1" vector-effect="non-scaling-stroke"/>'+
      '<polygon points="'+area+'" fill="url(#'+id+')"/>'+
      '<polyline points="'+mem.join(' ')+'" fill="none" style="stroke:var(--accent)" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" vector-effect="non-scaling-stroke"/>'+
      '<polyline points="'+load.join(' ')+'" fill="none" style="stroke:var(--warning)" stroke-width="1.2" stroke-dasharray="4 4" opacity=".8" vector-effect="non-scaling-stroke"/>'+
      '</svg>'+
      '<div class="legend"><span class="chip">内存 '+Math.round(Number(last.mem)||0)+'%</span>'+
      '<span class="chip dash">负载 '+(Number(last.load)||0).toFixed(2)+'</span>'+
      '<span class="legend-note">'+h.length+' 点 · '+esc(cores||'?')+' 核</span></div>';
  }

  function procTable(b){
    var list=b.procs||[];
    var agents=list.filter(function(p){return p.agent}).length;
    var head='<div class="tbl-head"><span>进程 · top '+list.length+(b.procs_total&&b.procs_total>list.length?' / '+b.procs_total:'')+'</span>'+
      (agents?'<span class="agent-count">◆ '+agents+' Agent</span>':'')+'</div>';
    if(!list.length){
      return head+'<div class="tbl-empty">'+esc(b.procs_err||'没有进程数据（执行端可能是旧版本）')+'</div>';
    }
    var rows=list.map(function(p){
      return '<tr'+(p.agent?' class="agent"':'')+'>'+
        '<td class="num mono">'+esc(p.pid)+'</td>'+
        '<td class="num">'+Math.round(Number(p.cpu)||0)+'%</td>'+
        '<td class="num col-opt">'+Math.round(Number(p.rss_mb)||0)+'M</td>'+
        '<td class="num col-opt">'+dur(p.etimes)+'</td>'+
        '<td class="cmd" title="'+esc(p.user||'')+' · '+esc(p.cmd)+'">'+(p.agent?'<span class="agent-mark">◆</span> ':'')+esc(p.cmd)+'</td>'+
        '<td class="act"><button class="kill" type="button" data-b="'+esc(b.name)+'" data-p="'+esc(p.pid)+'" data-cmd="'+esc(p.cmd)+'" title="停止该进程（SIGTERM）" aria-label="停止 PID '+esc(p.pid)+'">'+IC.power+'</button></td>'+
        '</tr>';
    }).join('');
    return head+'<div class="tbl-wrap" data-keepscroll="1"><table class="tbl">'+
      '<thead><tr><th class="num">PID</th><th class="num">CPU</th><th class="num col-opt">RSS</th><th class="num col-opt">时长</th><th>命令</th><th></th></tr></thead>'+
      '<tbody>'+rows+'</tbody></table></div>';
  }

  function systemFacts(b){
    var s=b.sys||{};
    var items=[];
    if(s.os) items.push(['系统',s.os+(s.kernel?' · '+s.kernel:'')]);
    if(s.cpu_model) items.push(['CPU',s.cpu_model]);
    if(s.swap_total_mb) items.push(['Swap',s.swap_used_mb+' / '+s.swap_total_mb+' MB']);
    if(s.zram_total_mb) items.push(['Zram',s.zram_used_mb+' / '+s.zram_total_mb+' MB']);
    if(s.uptime_s) items.push(['运行',dur(s.uptime_s)]);
    if(!items.length) return '';
    return '<dl class="kv">'+items.map(function(it){
      return '<div><dt>'+esc(it[0])+'</dt><dd title="'+esc(it[1])+'">'+esc(it[1])+'</dd></div>';
    }).join('')+'</dl>';
  }

  // 动态卡片：租约类一张一条、服务器类一台一张（统一 dynCard 渲染）。
  // 两类卡片的离线态不再直接铺在页面上：它们和传统卡片一起进折叠区
  // （见 renderOffline），避免离线卡片把在线卡片挤到屏幕外。
  function remainTxt(b){
    if(!b.expires_at) return '无到期时间';
    var remain=Number(b.remaining_s);
    if(!isFinite(remain)) remain=Number(b.expires_at)-Math.floor(Date.now()/1000);
    return remain>0?(dur(remain)+' 后到期'):'已过期';
  }
  function roleTone(role){
    switch(String(role||'').toLowerCase()){
      case 'active': return 'badge-success';
      case 'warm': case 'pool': return 'badge-info';
      case 'draining': return 'badge-warning';
      default: return 'badge-outline';
    }
  }
  function dynMeters(b){
    var jobPct=(Number(b.max_jobs)||0)?(Number(b.active)||0)/(Number(b.max_jobs)||1)*100:0;
    var sessPct=(Number(b.max_sessions)||0)?(Number(b.sessions)||0)/(Number(b.max_sessions)||1)*100:0;
    var memTotal=Number(b.mem_total_mb)||0, memAvail=Number(b.mem_avail_mb)||0;
    var memUsed=Math.max(0,memTotal-memAvail);
    var memPct=memTotal?memUsed/memTotal*100:0;
    var load=Number(b.load1)||0, cores=Number(b.cpu)||1;
    var loadPct=load/cores*100;
    return '<div class="meters">'+
      meter('任务槽',(b.active||0)+' / '+(b.max_jobs||0),jobPct,tone(jobPct))+
      meter('会话',(Number(b.max_sessions)||0)?((b.sessions||0)+' / '+b.max_sessions):'—',sessPct,tone(sessPct))+
      (memTotal?meter('内存',Math.round(memUsed)+' / '+Math.round(memTotal)+' MB',memPct,tone(memPct)):(Number(b.mem_pct)?meter('内存',Math.round(Number(b.mem_pct))+'%',Number(b.mem_pct),tone(Number(b.mem_pct))):''))+
      meter('负载',load.toFixed(2),loadPct,tone(loadPct))+
      '</div>';
  }
  // ---------- 卡片默认折叠 + 懒构建 ----------
  // CARD_OPEN 是展开态的内存；10s 刷新重渲染后仍保持。卡体只在展开时才
  // 拼字符串（进程表、系统画像、仪表），折叠态只有头部，DOM 里不留垃圾。
  var CARD_OPEN={};
  function cardOpen(b){return !!CARD_OPEN[b.name]}
  function cardShell(b,head,body){
    if(!cardOpen(b)) return '<article class="card" data-b="'+esc(b.name)+'">'+head+'</article>';
    var inner=(typeof body==='function')?body():body;
    return '<article class="card card-open" data-b="'+esc(b.name)+'">'+head+
      '<div class="card-body">'+inner+'</div></article>';
  }
  function cardToggle(b){
    var open=cardOpen(b);
    return '<button class="card-toggle" type="button" data-card-toggle="'+esc(b.name)+'" data-k="cardbtn-'+
      esc(b.name)+'" aria-expanded="'+(open?'true':'false')+'">'+(open?'收起':'详情')+'</button>';
  }
  // 折叠态用一行数字代替整块仪表，保证不展开也能看出机器忙不忙。
  function cardPeek(b){
    var bits=[];
    if(Number(b.max_jobs)) bits.push('槽 '+(Number(b.active)||0)+'/'+b.max_jobs);
    if(Number(b.max_sessions)) bits.push('会话 '+(Number(b.sessions)||0)+'/'+b.max_sessions);
    var memTotal=Number(b.mem_total_mb)||0;
    if(memTotal) bits.push('内存 '+Math.round(Math.max(0,memTotal-(Number(b.mem_avail_mb)||0)))+'/'+Math.round(memTotal)+'M');
    if(!memTotal&&Number(b.mem_pct)) bits.push('内存 '+Math.round(Number(b.mem_pct))+'%');
    if(Number(b.cpu)) bits.push('负载 '+(Number(b.load1)||0).toFixed(2)+'/'+b.cpu+' 核');
    return bits.join(' · ');
  }
  function cardPeekHtml(b){
    if(cardOpen(b)) return '';
    var t=cardPeek(b);
    return t?('<div class="card-peek">'+esc(t)+'</div>'):'';
  }

  // 动态卡（discovery 驱动）：kind 非空的卡片统一走这里渲染。provider/kind
  // 徽标、租约到期倒计时与 role、余额/续航/区域/规格、roots、代理信息全部
  // 按卡片字段条件渲染，字段缺失就不显示对应行；前端不判定任何 provider。
  function deviceActions(b){
    if(!ME.is_admin||!ME.devices_on||b.kind!=='server') return '';
    var op=b.device_op||{};
    var out='<div class="device-actions">';
    out+='<button class="btn mini-btn" type="button" data-dev-roots="'+esc(b.name)+'" data-roots="'+esc((b.roots||[]).join(','))+'">挂载</button>';
    out+='<button class="btn mini-btn" type="button" title="只影响面板显示：设备仍在线并参与调度；删除才会注销" data-dev-hide="'+esc(b.name)+'" data-hidden="'+(b.hidden?'1':'0')+'">'+(b.hidden?'取消隐藏':'隐藏')+'</button>';
    if(!b.deletable) return out+'</div>';
    if(op.state==='needs_force'){
      out+='<button class="btn danger mini-btn" type="button" data-dev-del="'+esc(b.name)+'" data-force="1">强制删除</button>';
    }else{
      var retry=op.state==='failed';
      out+='<button class="btn danger mini-btn" type="button" data-dev-del="'+esc(b.name)+'"'+(op.state&&!retry?' disabled':'')+'>'+(retry?'重试删除':'删除')+'</button>';
    }
    return out+'</div>';
  }
  function deviceStateBadge(b){
    var op=b.device_op||{};
    if(op.state==='draining') return badge('排空中','badge-warning',false);
    if(op.state==='needs_force') return badge('待确认强制','badge-warning',false);
    if(op.state==='deleting') return badge('删除中','badge-danger',false);
    if(op.state==='failed') return badge('删除失败','badge-danger',false);
    if(b.hidden) return badge('已隐藏','badge-outline',false);
    return '';
  }
  // metaGapText 把「未知字段」翻成用户能区分的一句话：未上报 = 等执行端
  // 上报；不适用 = 这种运行时本来就没有该字段。两者都不应该是 unknown。
  function metaGapText(b, field){
    var gaps=b.meta_unknown||[];
    var sawNotReported=false, sawNotApplicable=false;
    for(var i=0;i<gaps.length;i++){
      var g=gaps[i];
      if(field&&g.field!==field) continue;
      if(g.reason==='not_reported') sawNotReported=true;
      if(g.reason==='not_applicable') sawNotApplicable=true;
    }
    if(sawNotReported) return '未上报';
    if(sawNotApplicable) return '不适用';
    return '';
  }
  // metaGapList 把缺口逐字段写出来：区分“等上报”和“本来没有”，
  // 不再用一个笼统的 unknown 盖住两种完全不同的情况。
  function metaGapList(b){
    var gaps=b.meta_unknown||[];
    var label={runtime_kind:'类型',host:'主机',runtime_id:'实例',account:'账号'};
    var out=[];
    for(var i=0;i<gaps.length;i++){
      var g=gaps[i];
      var name=label[g.field]||g.field;
      var why=g.reason==='not_applicable'?'不适用':'未上报';
      out.push(name+' '+why);
    }
    return out.join(' · ');
  }
  function dynCard(b){
    // role 只对租约卡有意义（active/warm/pool/draining）：服务器卡没有角色，
    // 以前这里回落到 'unknown'，就是面板上那张 “unknown” 卡的来源。
    var role=b.role_badge||b.role||b.status||'';
    var nowS=Math.floor(Date.now()/1000);
    var chips=badge(b.ok?'在线':'离线', b.ok?'badge-success':'badge-danger', true);
    if(b.identity_mismatch) chips+=badge('身份不匹配','badge-danger',false);
    if(b.provider) chips+=badge(esc(b.provider),'badge-outline',false);
    // 徽标文案：provider 类别优先，其次运行时类型（server 卡也要显示
    // 具体运行时，如 leased 池的类型）；卡片类别 "server" 本身不是标签。
    var kindTxt=b.provider_kind||b.runtime_kind||(b.kind&&b.kind!=='server'?b.kind:'');
    if(kindTxt) chips+=badge(esc(kindTxt),'badge-outline',false);
    if(role) chips+=badge(esc(role), roleTone(role), false);
    if(b.expired) chips+=badge('已过期','badge-danger',false);
    chips+=deviceStateBadge(b);
    if(b.draining&&String(role).toLowerCase()!=='draining') chips+=badge('排空中','badge-warning',false);
    if(b.degraded) chips+=badge('降级','badge-warning',false);
    if(b.stale) chips+=badge('状态过期','badge-warning',false);
    if(Number(b.cooldown_until)>nowS) chips+=badge('冷却中','badge-warning',false);
    // 副标题：账号 → 主机 → 实例 id（能取到哪个用哪个）；都没有时显示
    // “未上报/不适用”，而不是把角色或 unknown 当副标题。
    var endpointParts=[];
    if(b.account) endpointParts.push(b.account);
    if(b.host) endpointParts.push(b.host);
    if(b.runtime_id) endpointParts.push(b.runtime_id);
    if(!endpointParts.length){
      var gapTxt=metaGapText(b);
      if(gapTxt) endpointParts.push(gapTxt);
    }
    if(!endpointParts.length&&b.status) endpointParts.push(b.status);
    var endpoint=endpointParts.join(' · ');
    var side=b.expires_at?'<span class="mono">'+esc(remainTxt(b))+'</span>'
      :'<span>'+(b.ok?(Math.round(Number(b.latency_ms)||0)+' ms'):'—')+'</span>';
    var head='<header class="card-head"><div class="card-id">'+
      '<div class="card-name"><h2>'+esc(b.name)+'</h2>'+chips+'</div>'+
      '<div class="card-endpoint mono" title="'+esc(b.url||'')+'">'+esc(endpoint||b.url||'—')+'</div>'+
      cardPeekHtml(b)+'</div>'+
      '<div class="card-side">'+side+
      (b.url&&b.expires_at?'<span class="mono" title="'+esc(b.url)+'">'+esc(b.url)+'</span>':'')+
      cardToggle(b)+'</div></header>';
    var body=deviceActions(b);
    var meta=[];
    if(b.provider) meta.push('<span>provider <b>'+esc(b.provider)+'</b></span>');
    if(b.provider_kind) meta.push('<span>类型 <b>'+esc(b.provider_kind)+'</b></span>');
    if(b.runtime_kind) meta.push('<span>运行时 <b>'+esc(b.runtime_kind)+'</b></span>');
    if(b.account) meta.push('<span>账号 <b>'+esc(b.account)+'</b></span>');
    if(b.host) meta.push('<span>主机 <b class="mono">'+esc(b.host)+'</b></span>');
    if(b.runtime_id) meta.push('<span>实例 <b class="mono">'+esc(b.runtime_id)+'</b></span>');
    if(b.health_name&&b.health_name!==b.name) meta.push('<span>自报名 <b class="mono">'+esc(b.health_name)+'</b></span>');
    if(b.aliases&&b.aliases.length) meta.push('<span title="同一 backend_url 上的其它注册名">别名 <b class="mono">'+esc((b.aliases||[]).join(' · '))+'</b></span>');
    var gapList=metaGapList(b);
    if(gapList) meta.push('<span>缺 <b>'+esc(gapList)+'</b></span>');
    if(role) meta.push('<span>角色 <b>'+esc(role)+'</b></span>');
    if(b.status) meta.push('<span>状态 <b>'+esc(b.status)+'</b></span>');
    // 离线卡要能回答“什么时候还在线、为什么掉”：残留条目靠对账清理，
    // 真离线则给出最后在线时间与探活原因，别只留一个“离线”。
    if(!b.ok){
      if(b.last_seen_at) meta.push('<span>最后在线 <b>'+esc(fmtAge(nowS-b.last_seen_at))+'</b></span>');
      if(b.state) meta.push('<span>原因 <b>'+esc(b.state_text||b.state)+'</b></span>');
    }
    if(b.region) meta.push('<span>区域 <b>'+esc(b.region)+'</b></span>');
    if(b.size) meta.push('<span>规格 <b>'+esc(b.size)+'</b></span>');
    if(b.instance_id) meta.push('<span>实例 <b class="mono">'+esc(b.instance_id)+'</b></span>');
    if(Number(b.drain_until)>nowS) meta.push('<span>排空至 '+esc(fmtTime(b.drain_until))+'</span>');
    if(b.expires_at) meta.push('<span>剩余 <b>'+esc(remainTxt(b))+'</b></span>');
    body+='<div class="card-meta">'+meta.join('')+'</div>';
    if(b.balance){
      var bal=b.balance;
      body+='<div class="card-meta"><span>余额 <b>'+esc(bal.amount===undefined?'—':Number(bal.amount).toFixed(2))+' '+esc(bal.currency||'')+'</b></span>'+
        (Number(bal.runway_h)?'<span>续航 <b>约 '+esc(Math.round(Number(bal.runway_h)||0))+' h</b></span>':'')+'</div>';
    }
    var roots=(b.roots||[]).join(' · ');
    if(roots){
      body+='<div class="card-meta"><span title="'+esc(roots)+'">roots <b>'+esc(roots)+'</b></span>'+
        '<span>会话上限 <b>'+esc(b.max_sessions||'—')+'</b></span></div>';
    }
    if(b.proxy){
      var p=b.proxy;
      body+='<div class="card-meta">'+
        '<span>代理 <b>'+esc(p.mode||'single')+'</b></span>'+
        '<span>连接 <b>'+esc(p.connections||0)+'</b></span>'+
        '<span>权重 <b>'+esc(p.weight)+'</b></span>'+
        (p.stale?badge('代理状态过期','badge-warning',false):'')+
        '</div>';
    }else if(!b.provider){
      body+='<div class="card-meta"><span class="tl-muted">代理状态未上报</span></div>';
    }
    body+=dynMetersOrNotice(b);
    return cardShell(b,head,body);
  }

  // dynMetersOrNotice 是动态卡片的画像区：
  //   - 探活成功：正常仪表；
  //   - 探活失败但有历史成功画像：继续显示仪表，并标注数据年龄
  //    （"画像为 42s 前"），不让整卡只剩一行错误；
  //   - 从未成功过：显示后端给的可读状态文案（state_text），原始探活错误
  //    只作为详情展示。
  function dynMetersOrNotice(b){
    var stale=!!b.profile_stale||Number(b.profile_age_s)>0;
    var hasNumbers=!!(Number(b.max_jobs)||Number(b.max_sessions)||Number(b.mem_total_mb)||Number(b.mem_pct)||
      Number(b.load1)||Number(b.sessions)||Number(b.active));
    var out='';
    if(b.ok){
      out+=dynMeters(b);
      if(stale) out+='<div class="card-meta"><span class="tl-muted">画像为 '+esc(dur(b.profile_age_s))+' 前</span></div>';
      return out;
    }
    out+='<div class="notice warning">'+IC.alert+'<span class="grow">'+esc(b.state_text||b.note||'探活失败')+'</span></div>';
    if(stale&&hasNumbers){
      out+=dynMeters(b);
      out+='<div class="card-meta"><span class="tl-muted">画像为 '+esc(dur(b.profile_age_s))+' 前（探活失败，沿用上次成功数据）</span></div>';
    }
    if(b.relay_reject) out+='<div class="card-meta"><span class="tl-muted">最近 REGISTER 被拒：'+esc(b.relay_reject)+'</span></div>';
    if(b.probe_err&&b.probe_err!==(b.state_text||'')) out+='<div class="card-meta"><span class="tl-muted mono" title="'+esc(b.probe_err)+'">探活详情：'+esc(b.probe_err)+'</span></div>';
    return out;
  }

  function card(b){
    if(b.kind) return dynCard(b);
    return legacyCard(b);
  }
  function legacyCard(b){
    var s=b.sys||{};
    var live=!!(b.ok&&s&&s.ok);
    var head='<header class="card-head"><div class="card-id">'+
      '<div class="card-name"><h2>'+esc(b.name)+'</h2>'+
      badge(b.ok?'在线':'离线',b.ok?'badge-success':'badge-danger',true)+
      '<span class="tag">'+(b.local?'本机':'远端')+'</span></div>'+
      '<div class="card-endpoint mono" title="'+esc(b.url||'')+'">'+esc(b.url||(b.local?'local':''))+'</div>'+
      cardPeekHtml(b)+'</div>'+
      '<div class="card-side"><span>'+(b.ok?(Math.round(Number(b.latency_ms)||0)+' ms'):'—')+'</span>'+
      (live&&s.uptime_s?'<span>运行 '+dur(s.uptime_s)+'</span>':'')+
      cardToggle(b)+'</div></header>';
    var body='';
    if(!b.ok){
      body+='<div class="notice danger">'+IC.alert+'<span class="grow">'+esc(b.note||b.err||'后端不可达')+'</span></div>';
    }else if(!live){
      body+='<div class="notice warning">'+IC.alert+'<span class="grow">'+esc(b.err||'执行端暂时没有返回系统画像')+'</span></div>';
    }else{
      var memTotal=Number(s.mem_total_mb)||0, memFree=Number(s.mem_avail_mb)||0;
      var memUsed=Math.max(0,memTotal-memFree);
      var memPct=memTotal?memUsed/memTotal*100:0;
      var load=Number(s.load1)||0;
      var cores=Number(s.cpu)||1;
      var loadPct=load/cores*100;
      var disk=clamp(s.disk_used_pct,0,100);
      var swap=Number(s.swap_total_mb)||0, swapUsed=Number(s.swap_used_mb)||0;
      var swapPct=swap?swapUsed/swap*100:0;
      var jobPct=(Number(b.max_jobs)||0)?(Number(b.active)||0)/(Number(b.max_jobs)||1)*100:0;
      var sessPct=(Number(b.max_sessions)||0)?(Number(b.sessions)||0)/(Number(b.max_sessions)||1)*100:0;
      body+='<div class="card-meta">'+
        '<span><b>'+esc(cores)+'</b> 核</span>'+
        '<span><b>'+esc(s.procs||0)+'</b> 进程</span>'+
        '<span>网络 ↓'+rate(s.net_rx_bps)+' ↑'+rate(s.net_tx_bps)+'</span>'+
        (b.session_idle_s?'<span>会话回收 '+Math.round(b.session_idle_s/60)+'m</span>':'')+
        '</div>';
      body+='<div class="meters">'+
        meter('任务槽',(b.active||0)+' / '+(b.max_jobs||0),jobPct,tone(jobPct))+
        meter('会话',(Number(b.max_sessions)||0)?((b.sessions||0)+' / '+b.max_sessions):'—',sessPct,tone(sessPct))+
        meter('内存',Math.round(memUsed)+' / '+Math.round(memTotal)+' MB',memPct,tone(memPct))+
        meter('负载',load.toFixed(2),loadPct,tone(loadPct))+
        (disk?meter('磁盘',Math.round(disk)+'%',disk,tone(disk)):'')+
        (swap?meter('Swap',Math.round(swapUsed)+' / '+Math.round(swap)+' MB',swapPct,tone(swapPct)):'')+
        '</div>';
      body+='<div class="chart" data-spark="1"></div>';
    }
    // 卡体懒构建：只有展开时才拼系统画像与进程表（procTable 是最重的一段）。
    return cardShell(b,head,function(){
      var inner=systemFacts(b)+procTable(b);
      var agents=(b.procs||[]).filter(function(p){return p.agent}).length;
      var out=body;
      if(live&&inner){
        out+='<details class="more" data-k="more-'+(b.name||'')+'"'+(agents?' data-open="1" open':'')+'>'+
          '<summary>系统画像与进程'+IC.chevD+'</summary><div class="more-body">'+inner+'</div></details>';
      }
      return out;
    });
  }

  function emptyBackends(total){
    if(total>0){
      return '<div class="empty-state">'+IC.server+'<strong>暂无在线执行端</strong><p>离线后端收在下方折叠区里，恢复连接后自动回到这里。</p></div>';
    }
    return '<div class="empty-state">'+IC.server+'<strong>还没有后端</strong><p>在 <code>~/.config/bridge/backends.json</code> 里添加后端后，这里会自动出现。</p></div>';
  }

  function qrow(t,label,x){
    return '<li class="qrow">'+badge(label,'badge-'+t,true)+
      '<span class="when mono">'+(x.elapsed_s?dur(x.elapsed_s):'—')+'</span>'+
      '<span class="cmd" title="'+esc(x.cmd)+'">'+esc(x.cmd)+'</span>'+
      '<span class="pid">#'+esc(x.pid)+'</span></li>';
  }

  function queuePanel(q){
    // 未配置，或本机根本没部署 heavy-queue（状态文件不存在）时整块隐藏。
    // 读失败/解析失败不算 missing，仍需显示红色错误卡片。
    if(!q||!q.path||q.missing) return '';
    if(!q.available){
      return '<section class="panel"><header class="panel-head"><div><h2>串行闸门</h2><p>heavy-queue</p></div>'+
        '<span class="badge badge-danger">不可用</span></header>'+
        '<div class="panel-body"><div class="notice danger">'+IC.alert+'<span class="grow">读不到状态文件：'+esc(q.err||q.path||'未知错误')+'</span></div></div></section>';
    }
    var runs=(q.running||[]).slice(), waits=(q.queued||[]).slice();
    var longest=0;
    waits.forEach(function(x){longest=Math.max(longest,Number(x.elapsed_s)||0)});
    var rows=runs.map(function(x){return qrow('success','运行',x)}).join('')+
      waits.map(function(x){return qrow('warning','等待',x)}).join('');
    return '<section class="panel"><header class="panel-head"><div><h2>串行闸门</h2>'+
      '<p>heavy-queue · 并发上限 '+(q.max_concurrent||0)+' · 只读</p></div>'+
      '<span class="badge '+(q.enabled?'badge-success':'badge-outline')+'"><span class="dot"></span>'+(q.enabled?'启用':'停用')+'</span></header>'+
      '<div class="panel-body"><div class="qfacts">'+
      '<div><span>运行</span><strong>'+esc(q.running_n||0)+'</strong></div>'+
      '<div><span>排队</span><strong>'+esc(q.queued_n||0)+'</strong></div>'+
      '<div><span>最长等待</span><strong>'+(waits.length?dur(longest):'—')+'</strong></div>'+
      '</div>'+
      (rows?'<ul class="qlist">'+rows+'</ul>':'<div class="empty-inline">当前没有排队或运行中的重活</div>')+
      (q.ts?'<p class="q-ts">状态更新于 '+esc(q.ts)+'</p>':'')+
      '</div></section>';
  }

  function laneLedgerPanel(v){
    if(!v) return '';
    if(v.empty) return '<section class="panel"><header class="panel-head"><div><h2>Lane 账本</h2><p>实时状态 · 结算自动评估 · 只读</p></div><span class="badge badge-outline"><span class="dot"></span>空</span></header><div class="panel-body"><div class="empty-inline">暂无 lane 账本记录；bridge lane-ledger register/scan 后显示。</div></div></section>';
    var counts=v.counts||{}, lanes=(v.lanes||[]).slice(0,10), evs=(v.evaluations||[]).slice(0,8);
    var rows=lanes.map(function(x){
      var tone=x.state==='settled'||x.state==='merged'||x.state==='deployed'?'success':(x.state==='blocked'||x.state==='abandoned'?'danger':(x.state==='stalled'?'warning':''));
      var sub=esc(x.model||'—')+(x.task_class?' · '+esc(x.task_class):'')+(x.branch?' · '+esc(x.branch):'');
      return '<li class="qrow">'+badge(x.state||'?','badge-'+(tone||'outline'),true)+
        '<span class="cmd" title="'+esc(x.lane_id)+'">'+esc(x.lane_id)+'</span>'+
        '<span class="pid" title="'+sub+'">'+sub+(x.heartbeat_live?' · live':'')+'</span></li>';
    }).join('');
    var evrows=evs.map(function(e){
      var tone=e.verdict==='pass'?'success':(e.verdict==='warn'?'warning':'danger');
      return '<li class="qrow">'+badge(e.verdict||'?','badge-'+tone,true)+
        '<span class="when mono">'+esc(e.score)+'</span>'+
        '<span class="cmd" title="'+esc(e.lane_id)+'">'+esc(e.lane_id)+'</span>'+
        '<span class="pid" title="'+esc(e.conclusion||'')+'">'+esc(e.model||'—')+(e.failure_class&&e.failure_class!=='none'?' · '+esc(e.failure_class):'')+' · '+esc(e.conclusion||'')+'</span></li>';
    }).join('');
    return '<section class="panel"><header class="panel-head"><div><h2>Lane 账本</h2><p>统一 DB 真相源 · 心跳/结算/评估聚合 · 只读</p></div>'+
      '<span class="badge '+(v.by_model&&v.by_model.length?'badge-success':'badge-outline')+'"><span class="dot"></span>'+(lanes.length+' lanes')+'</span></header>'+
      '<div class="panel-body"><div class="qfacts">'+
      '<div><span>运行中</span><strong>'+esc((counts.running||0)+(counts.dispatching||0))+'</strong></div>'+
      '<div><span>已结算</span><strong>'+esc((counts.settled||0)+(counts.merged||0)+(counts.deployed||0))+'</strong></div>'+
      '<div><span>停滞/阻塞</span><strong>'+esc((counts.stalled||0)+(counts.blocked||0))+'</strong></div>'+
      '<div><span>评估</span><strong>'+esc(evs.length)+'</strong></div>'+
      '</div>'+
      (rows?'<ul class="qlist">'+rows+'</ul>':'<div class="empty-inline">暂无 lane</div>')+
      (evrows?'<h3 style="margin:12px 0 4px;font-size:13px">最近评估</h3><ul class="qlist">'+evrows+'</ul>':'')+
      '</div></section>';
  }
  async function loadLedger(){
    var box=$('#ledgerbox'); if(!box) return;
    try{
      var r=await fetch('api/lane-ledger',{cache:'no-store'});
      if(!r.ok) return;
      var data=await r.json();
      box.innerHTML=laneLedgerPanel(data);
    }catch(e){}
  }
  function laneQueuePanel(v){
    if(!v) return '';
    if(v.missing){
      return '<section class="panel"><header class="panel-head"><div><h2>Lane 队列</h2>'+
        '<p>SQLite 持久票据 · 只读</p></div>'+
        '<span class="badge badge-outline"><span class="dot"></span>未启用</span></header>'+
        '<div class="panel-body"><div class="empty-inline">尚未创建 lane 队列；bridge laneq 首次运行时会自动初始化。</div></div></section>';
    }
    var s=v.stats||{};
    var tickets=(v.tickets||[]).filter(function(t){
      return t.state==='queued'||t.state==='granted'||t.state==='dispatched'||t.state==='unknown';
    }).slice(0,12);
    function toneFor(t){
      if(t.state==='queued') return 'warning';
      if(t.state==='granted'||t.state==='dispatched') return 'success';
      return 'danger';
    }
    function when(ms){return ms?new Date(ms).toISOString().slice(11,19):'—'}
    var rows=tickets.map(function(t){
      var sub=esc(t.agent_type||'')+(t.backend?' → '+esc(t.backend):'')+
        (t.last_error?' · '+esc(t.last_error):'');
      return '<li class="qrow">'+badge(t.state||'?', 'badge-'+toneFor(t), true)+
        '<span class="when mono">'+esc(when(t.enqueued_at_ms))+'</span>'+
        '<span class="cmd" title="'+esc(t.dispatch_id||t.ticket_id||'')+'">'+esc(t.dispatch_id||t.ticket_id||'')+'</span>'+
        '<span class="pid" title="'+sub+'">'+sub+'</span></li>';
    }).join('');
    return '<section class="panel"><header class="panel-head"><div><h2>Lane 队列</h2>'+
      '<p>SQLite 持久票据 · 并发上限/深度 '+(s.depth||0)+' / '+(s.max_depth||0)+' · 只读</p></div>'+
      '<span class="badge '+(s.failed||s.unknown?'badge-warning':'badge-success')+'"><span class="dot"></span>运行中</span></header>'+
      '<div class="panel-body"><div class="qfacts">'+
      '<div><span>排队</span><strong>'+esc(s.queued||0)+'</strong></div>'+
      '<div><span>已派发</span><strong>'+esc(s.dispatched||0)+'</strong></div>'+
      '<div><span>未知/失败</span><strong>'+esc((s.unknown||0)+'/'+(s.failed||0))+'</strong></div>'+
      '</div>'+
      (rows?'<ul class="qlist">'+rows+'</ul>':'<div class="empty-inline">当前没有活动 lane 票据</div>')+
      (v.generated_ms?'<p class="q-ts">状态读取于 '+esc(when(v.generated_ms))+' UTC</p>':'')+
      '</div></section>';
  }

  function laneQueueErr(err){
    if(!err) return '';
    return '<section class="panel"><header class="panel-head"><div><h2>Lane 队列</h2><p>SQLite 持久票据</p></div>'+
      '<span class="badge badge-danger">不可读</span></header>'+
      '<div class="panel-body"><div class="notice danger">'+IC.alert+'<span class="grow">'+esc(err)+'</span></div></div></section>';
  }

  function emptyQueue(){return ''}

  // ---------- 执行端卡片：可见窗口式按需渲染 ----------
  // 卡片总量可能是几十张（每张一条动态租约）：首屏只渲染 CARD_BATCH 张在线
  // 卡片，滚到底部哨兵（或手动点“加载更多”）时再补下一批；加上卡片默认折叠，
  // 单次刷新要拼的 HTML 与 DOM 节点都不是全量。
  // 离线卡片不分页：它们默认收在折叠区里，不点开根本不进 DOM。
  var CARD_BATCH=6, gridLimit=CARD_BATCH, gridObs=null;
  var LAST_ONLINE=[], LAST_OFFLINE=[], LAST_TOTAL=0;
  // OFFLINE_OPEN 是折叠区的展开态：默认收起（只露区头），10s 刷新不重置。
  var OFFLINE_OPEN=false;
  function offlineGroupHtml(offline){
    if(!offline.length) return '';
    var open=OFFLINE_OPEN;
    var body=open?('<div class="grid offline-grid">'+offline.map(card).join('')+'</div>'):'';
    return '<section class="offline-group" data-offline="1">'+
      '<button class="offline-head" type="button" data-offline-toggle="1" data-k="offline-toggle"'+
      ' aria-expanded="'+(open?'true':'false')+'"'+
      ' title="'+(open?'收起离线后端':'展开离线后端')+'">'+
      '<span class="offline-title">离线 ('+offline.length+')</span>'+
      '<span class="offline-note">'+(open?'点击收起':'默认收起 · 点击展开')+'</span>'+
      '<span class="offline-chev">'+IC.chevD+'</span>'+
      '</button>'+body+'</section>';
  }
  function renderOffline(){
    var offline=LAST_OFFLINE||[];
    patch(offlineBox,offlineGroupHtml(offline));
    if(OFFLINE_OPEN&&offline.length) decorateTables(offlineBox);
  }
  function renderGrid(){
    var online=LAST_ONLINE||[], total=LAST_TOTAL||0;
    if(!online.length){
      // 全离线也要留出折叠区：在线区显示提示，离线卡片仍可展开查看。
      patch(grid,emptyBackends(total));
      stopGridObs();
      renderOffline();
      return;
    }
    gridLimit=Math.min(Math.max(gridLimit,CARD_BATCH),online.length);
    var vis=online.slice(0,gridLimit);
    var html=vis.map(card).join('');
    if(vis.length<online.length){
      html+='<div class="grid-end" data-grid-sentinel="1"><button class="grid-more" type="button" data-grid-more="1">加载更多 · 还有 '+
        (online.length-vis.length)+' 张（滚动到底部自动加载）</button></div>';
    }else if(online.length>CARD_BATCH){
      html+='<div class="grid-end"><span class="grid-note">已显示全部 '+online.length+' 张卡片</span></div>';
    }
    patch(grid,html);
    // 趋势图只能给已展开的卡片填：折叠卡片没有 [data-spark] 节点。
    vis.forEach(function(b){
      if(!(b.ok&&b.sys&&b.sys.ok)) return;
      var el=grid.querySelector('[data-b="'+String(b.name).replace(/"/g,'\\"')+'"]');
      if(!el) return;
      var chart=el.querySelector('[data-spark]');
      if(chart) chart.innerHTML=spark(b,Number(b.sys.cpu)||1);
    });
    // 展开卡片带的进程表也要补上窄屏列名。
    decorateTables(grid);
    watchGridSentinel();
    renderOffline();
  }
  function stopGridObs(){ if(gridObs){gridObs.disconnect();gridObs=null} }
  function gridMore(){
    gridLimit+=CARD_BATCH;
    renderGrid();
  }
  function watchGridSentinel(){
    stopGridObs();
    if(!('IntersectionObserver' in window)) return;
    var s=grid.querySelector('[data-grid-sentinel]');
    if(!s) return;
    gridObs=new IntersectionObserver(function(es){
      for(var i=0;i<es.length;i++){
        if(es[i].isIntersecting){ stopGridObs(); gridMore(); return; }
      }
    },{rootMargin:'240px 0px'});
    gridObs.observe(s);
  }
  document.addEventListener('click',function(e){
    if(e.target.closest('[data-grid-more]')){ gridMore(); return; }
    if(e.target.closest('[data-offline-toggle]')){ OFFLINE_OPEN=!OFFLINE_OPEN; renderGrid(); return; }
    var tg=e.target.closest('[data-card-toggle]');
    if(!tg) return;
    var n=tg.getAttribute('data-card-toggle');
    if(CARD_OPEN[n]) delete CARD_OPEN[n]; else CARD_OPEN[n]=true;
    renderGrid();
  });

  function render(st){
    // 删除完成的卡片先短暂显示「已删除」，随后从列表消失（不等下一轮
    // 采集把后端移除；刷新后超过窗口的已删除卡也不再出现）。
    var nowS=Date.now()/1000;
    var rawAll=((st&&st.backends)||[]).filter(function(b){
      var op=b.device_op||{};
      return op.state!=='deleted' || (nowS-(op.updated||0)<6);
    });
    var hiddenCount=rawAll.filter(function(b){return b.hidden}).length;
    var all=SHOW_HIDDEN?rawAll:rawAll.filter(function(b){return !b.hidden});
    var db=$('#deviceBar');
    if(db){db.hidden=!(ME.is_admin&&ME.devices_on);var hc=$('#hiddenCount');if(hc)hc.textContent=hiddenCount;
      var sh=$('#showHidden');if(sh)sh.checked=SHOW_HIDDEN;}
    // 在线/离线分组：主网格只放在线卡片，离线卡片（传统卡 + 动态卡）统一
    // 收进离线折叠区，默认收起。原来只隐藏传统离线卡的规则随之退役。
    var online=all.filter(function(b){return b.ok});
    var offline=all.filter(function(b){return !b.ok});
    // bs 只含在线卡片：画像/内存/负载与卡片网格口径。
    var bs=online;
    var live=bs.filter(function(b){return b.sys&&b.sys.ok});
    var ov=st&&st.overview;
    // 概览优先用服务端口径（全部池 + 别名去重 + 隐藏排除 + 探活失败标不完整）；
    // 老版本快照没有 overview 时退回前端对可见在线卡的汇总。
    var okN=ov?Number(ov.online)||0:bs.length;
    var total=ov?Number(ov.total)||0:all.length;
    var maxJobs=0,act=0,maxSess=0,sess=0,maxSessUnknown=!!(ov&&ov.max_sessions_unknown);
    if(ov){
      maxJobs=Number(ov.max_jobs)||0;
      act=Number(ov.active)||0;
      maxSess=Number(ov.max_sessions)||0;
      sess=Number(ov.sessions)||0;
    }else{
      bs.forEach(function(b){
        maxJobs+=Number(b.max_jobs)||0;
        act+=Number(b.active)||0;
        maxSess+=Number(b.max_sessions)||0;
        sess+=Number(b.sessions)||0;
      });
    }
    var jobPct=maxJobs?act/maxJobs*100:0;
    var sessPct=maxSess?sess/maxSess*100:0;
    var dataWarn=(ov&&ov.incomplete)?' · 数据不完整':'';
    var dataMissing=!!(ov&&ov.data_source_missing);
    var ovSessStatus=(ov&&ov.sessions_status)||'';
    var badSources=((ov&&ov.data_sources)||[]).filter(function(s){
      return s&&s.expected&&s.status!=='ok';
    });
    var badSourceNames=badSources.map(function(s){return s.label||s.source});
    var memSum=0,memWorst=0,memWorstName='',loadSum=0,cores=0;
    live.forEach(function(b){
      var s=b.sys||{};
      var total=Number(s.mem_total_mb)||0;
      var p=total?Math.max(0,total-(Number(s.mem_avail_mb)||0))/total*100:0;
      memSum+=p;
      if(p>=memWorst){memWorst=p;memWorstName=b.name}
      loadSum+=Number(s.load1)||0;
      cores+=Number(s.cpu)||1;
    });
    var memAvg=live.length?memSum/live.length:0;
    var loadAvg=live.length?loadSum/live.length:0;
    var loadPct=cores?loadAvg/cores*100:0;

    avail.innerHTML='<strong>'+okN+'</strong><span>/ '+total+'</span>';
    var segN=Math.max(0,Math.min(80,okN));
    var segs='';
    for(var si=0;si<segN;si++) segs+='<i class="ok" style="flex:1"></i>';
    segbar.innerHTML=segs||'<i class="none" style="flex:1"></i>';

    // 池名/标签全部由服务端 overview.pools 下发（discovery 驱动，不写死
    // provider 名单）；这里只建 key→label 查找表用于“数据不完整”提示。
    var poolLabels={};
    ((ov&&ov.pools)||[]).forEach(function(p){poolLabels[p.pool]=p.label||p.pool});
    var incNames=[], missNames=[], staleNames=[];
    if(ov&&ov.incomplete){
      incNames=(ov.incomplete_pools||[]).map(function(k){return poolLabels[k]||k});
    }
    if(ov&&ov.data_source_missing){
      missNames=(ov.data_source_missing_pools||[]).map(function(k){return poolLabels[k]||k});
    }
    if(ov&&ov.data_source_stale){
      staleNames=(ov.data_source_stale_pools||[]).map(function(k){return poolLabels[k]||k});
    }
    var caption='采集于 '+fmtTime(st&&st.ts)+' · 10s 自动刷新';
    if(!total) caption=(ov&&ov.hidden?('没有可见后端（隐藏 '+ov.hidden+'）'):'还没有配置后端')+' · 10s 自动刷新';
    else if(!okN) caption='暂无在线执行端 · 10s 自动刷新';
    if(ov&&ov.data_source_missing){
      caption+=' · <span class="bad">数据源缺失/No Data'+(missNames.length?('（'+esc(missNames.join('、'))+'）'):'')+'</span>';
    } else if(ov&&ov.data_source_stale){
      caption+=' · <span class="bad">数据源过期/Stale'+(staleNames.length?('（'+esc(staleNames.join('、'))+'）'):'')+'</span>';
    } else if(ov&&ov.incomplete){
      caption+=' · <span class="bad">数据不完整'+(incNames.length?('（'+esc(incNames.join('、'))+'）'):'')+'</span>';
    }
    if(badSourceNames.length){
      caption+=' · <span class="bad" title="'+esc(badSources.map(function(s){
        return (s.label||s.source)+': '+(s.status==='error'?'Error':'No Data')+
          (s.error?(' - '+s.error):'')+(s.age_s!=null?(' · '+s.age_s+'s'):'');
      }).join('\n'))+'">No Data/Error '+badSources.length+' 源</span>';
    }
    sub.innerHTML=caption;
    var ps=$('#poolSplit');
    if(ps){
      var pools=(ov&&ov.pools)||[];
      ps.hidden=!pools.length;
      if(pools.length){
        var ph=pools.map(function(p){
          var label=p.label||p.pool;
          var missing=!!p.data_source_missing;
          var sessStatus=p.sessions_status||'';
          var sessNoData=missing||sessStatus==='no_data';
          var sessErr=sessStatus==='error';
          var sessStale=!!p.data_source_stale||sessStatus==='stale';
          var sessTitle=p.sessions_error||p.incomplete_note||'数据源缺失';
          if(p.sessions_age_s!=null) sessTitle+=' · age '+p.sessions_age_s+'s';
          var warn=(sessErr||sessNoData)?(' <span class="bad" title="'+esc(sessTitle)+'">'+(sessErr?'Error':'No Data')+'</span>'):
            (sessStale?' <span class="bad" title="'+esc(sessTitle)+'">Stale过期</span>':
            (p.incomplete?' <span class="bad" title="'+esc(p.incomplete_note||'探活失败')+'">数据不完整</span>':''));
          var sessCell=sessErr?('<span class="bad" title="'+esc(sessTitle)+'">Error</span>'):
            sessNoData?('<span class="bad" title="'+esc(sessTitle)+'">No Data</span>'):
            esc((Number(p.sessions)||0)+' / '+(Number(p.max_sessions)?String(p.max_sessions):'—'));
          return '<span class="pool-chip'+(p.incomplete?' is-incomplete':'')+'">'+
            '<strong>'+esc(label)+'</strong>'+
            '<span>槽 '+esc((Number(p.active)||0)+' / '+(Number(p.max_jobs)||0))+'</span>'+
            '<span>会话 '+sessCell+'</span>'+
            '<span>在线 '+esc((Number(p.online)||0)+' / '+(Number(p.total)||0))+'</span>'+
            warn+'</span>';
        }).join('');
        if(ps.__h!==ph){ps.innerHTML=ph;ps.__h=ph}
      }else if(ps.__h!==''){ps.innerHTML='';ps.__h=''}
    }
    var rcEl=$('#sessionRecon');
    var rec=(ov&&ov.session_reconcile)||(st&&st.session_reconcile)||null;
    if(rcEl){
      if(rec&&rec.sources&&rec.sources.length){
        var rbad=!!(rec.mismatch||rec.degraded);
        var rh='<div class="recon-head"><strong>会话三源对账</strong>'+
          '<span class="'+(rbad?'bad':'ok')+'" title="'+esc(rec.scope||'')+'">'+esc(rec.summary||'')+'</span>'+
          (rec.age_s!=null?'<span>age '+esc(rec.age_s)+'s</span>':'')+'</div>'+
          '<div class="recon-grid">'+rec.sources.map(function(src){
            var bad=src.status!=='ok'||!!src.stale;
            var val=(src.status==='ok'&&src.count!=null)?String(src.count):
              (src.status==='error'?'Error':src.status==='stale'?'Stale':'No Data');
            var meta=[];
            if(src.age_s!=null) meta.push('age '+src.age_s+'s');
            if(src.stale) meta.push('stale');
            if(src.by_pool){
              Object.keys(src.by_pool).sort().forEach(function(k){
                meta.push(k+' '+Number(src.by_pool[k]||0));
              });
            }
            var tip=(src.scope||'')+(src.detail?(' · '+src.detail):'')+(src.error?(' · '+src.error):'');
            return '<div class="recon-src'+(bad?' is-bad':'')+'" title="'+esc(tip)+'">'+
              '<span class="recon-label">'+esc(src.label||src.key)+'</span>'+
              '<strong>'+esc(val)+'</strong>'+
              '<span class="recon-unit">'+esc(src.unit||'')+'</span>'+
              (meta.length?'<span class="recon-meta">'+esc(meta.join(' · '))+'</span>':'')+
              '</div>';
          }).join('')+'</div>';
        if(rec.checks&&rec.checks.length){
          rh+='<div class="recon-checks">'+rec.checks.map(function(c){
            return '<span class="recon-check'+(c.status!=='ok'?' is-bad':'')+'" title="'+esc(c.message||'')+'">'+esc(c.message||c.key)+'</span>';
          }).join('')+'</div>';
        }
        rcEl.hidden=false;
        if(rcEl.__h!==rh){rcEl.innerHTML=rh;rcEl.__h=rh}
      }else{
        rcEl.hidden=true;
        if(rcEl.__h!==''){rcEl.innerHTML='';rcEl.__h=''}
      }
    }

    var queuedN=Number((st&&st.queue&&st.queue.queued_n)||0);
    var runningQ=Number((st&&st.queue&&st.queue.running_n)||0);
    var jobSub=maxJobs?('占用 '+Math.round(jobPct)+'%'+(queuedN?' · 排队 '+queuedN:'')):
      (queuedN?('排队 '+queuedN+(runningQ?' · 运行 '+runningQ:'')):'未设置上限');
    var recMismatch=!!(rec&&(rec.mismatch||rec.degraded));
    var sessSub=maxSess?('占用 '+Math.round(sessPct)+'%'):(maxSessUnknown?'上限未知（未按 0 计）':'未设置上限');
    sessSub+=' · registry+转录增长，与任务槽分开';
    if(ov&&ov.sessions_age_s!=null) sessSub+=' · age '+ov.sessions_age_s+'s';
    sessSub+=dataWarn+(dataMissing?' · 数据源缺失':'')+((ov&&ov.data_source_stale)?' · 数据源过期/Stale':'')+(rec&&rec.summary?' · '+rec.summary:'');
    jobSub+=dataWarn;
    setFact('Jobs',maxJobs?(act+' / '+maxJobs):'—',jobSub,(maxJobs||queuedN)?tone(queuedN?Math.min(100,jobPct+queuedN*20):jobPct):'');
    var sessFactVal=(ovSessStatus==='error')?'Error':
      ((ovSessStatus==='no_data'||(dataMissing&&!sess&&!maxSess))?'No Data':
      (maxSess?(sess+' / '+maxSess):(maxSessUnknown?(sess+' / —'):'—')));
    setFact('Sess',sessFactVal,sessSub,(recMismatch||dataMissing||ovSessStatus==='error')?'bad':(maxSess?tone(sessPct):''));
    setFact('Mem',live.length?(Math.round(memAvg)+'%'):'—',
      live.length?(memWorstName?'峰值 '+memWorstName+' '+Math.round(memWorst)+'%':'峰值 —'):'等待画像',
      live.length?tone(memWorst):'');
    setFact('Load',live.length?loadAvg.toFixed(2):'—',
      live.length?((cores||'?')+' 核 · '+live.length+' 台画像'):'等待画像',
      live.length?tone(loadPct):'');

    var sc=st&&st.sched, sf=$('#factSched');
    if(sc){
      sf.hidden=false;
      var headroom=(Number(sc.high_mb)>0)?Math.max(0,Number(sc.high_mb)-Number(sc.working_mb)):(Number(sc.headroom_mb)||0);
      var cliN=Number(sc.local_cli)||0, cliMax=Number(sc.max_local_cli)||0;
      var adapterN=Number(sc.local_adapters)||0, adapterMax=Number(sc.max_local_adapters)||0;
      var adapterStatus=String(sc.adapters_status||'');
      var adapterTxt=(adapterStatus==='error')?'adapter Error':
        (adapterStatus==='no_data')?'adapter No Data':
        (adapterStatus==='degraded')?('adapter '+adapterN+'/'+adapterMax+'（降级扫描）'):
        ('adapter '+adapterN+'/'+adapterMax);
      var schedTone=cliMax>0&&cliN>=cliMax?'warn':tone(cliMax?cliN/cliMax*100:0);
      if(adapterStatus==='error'||adapterStatus==='no_data'||adapterStatus==='degraded') schedTone='warn';
      // leased 池汇总：Sched 卡片展示池子在线台数、总负载与最闲的一台，
      // 而不是只贴第一条租约。租约细节在各自的卡片上。
      var poolTxt='', poolWarn=false;
      var pool=sc.colab_pool;
      if(pool&&Number(pool.total)>0){
        poolTxt=' · '+esc(pool.provider||'leased')+' 在线 '+esc(pool.online)+'/'+esc(pool.total);
        poolTxt+=' 负载 '+(Number(pool.load1)||0).toFixed(2);
        if(pool.idle_backend) poolTxt+=' · 最闲 '+esc(pool.idle_backend)+' '+(Number(pool.idle_load1)||0).toFixed(2);
        if(Number(pool.draining)>0) poolTxt+=' · 排空 '+esc(pool.draining);
        if(Number(pool.expired)>0) poolTxt+=' · 过期 '+esc(pool.expired);
        if(Number(pool.draining)>0||Number(pool.expired)>0||Number(pool.online)<Number(pool.total)) poolWarn=true;
      }else{
        // 未配置租约文件时保持旧展示：单条租约状态 + 排空/冷却标记。
        var cleases=(sc.colab&&sc.colab.leases)||[];
        if(cleases.length){
          var cl=cleases[0], nowS=Math.floor(Date.now()/1000);
          var remain=cl.expires_at?cl.expires_at-nowS:0;
          poolTxt=' · leased '+esc(cl.status||'?')+(remain>0?(' '+Math.round(remain/60)+'m'):'');
          if(remain<=0&&cl.expires_at) poolWarn=true;
          var ctl=sc.colab.control&&sc.colab.control[cl.backend];
          if(ctl&&ctl.drain_until>nowS){poolTxt+=' drain';poolWarn=true}
          var hl=sc.colab.health&&sc.colab.health[cl.backend];
          if(hl&&hl.cooldown_until>nowS){poolTxt+=' cool';poolWarn=true}
        }
      }
      if(poolWarn) schedTone='warn';
      var eq=(st&&st.exec_queue)||[];
      var eqTxt='';
      if(st&&st.exec_queue_on){
        var eqStatus=st.exec_queue_status;
        eqTxt=' · 执行排队 '+(eqStatus==='ok'?eq.length:eqStatus==='error'?'Error':'No Data');
        if(eq.length||eqStatus!=='ok') schedTone='warn';
      }
      var lq=st&&st.lane_queue&&st.lane_queue.stats;
      var lqTxt=lq?(' · lane 队列 '+(lq.queued||0)+'/'+(lq.max_depth||0)):'';
      if(lq&&(lq.queued||0)>0) schedTone='warn';
      setFact('Sched',cliN+' / '+cliMax,
        '余量 '+Math.round(headroom)+'MB · '+adapterTxt+' · '+(sc.mode||'')+poolTxt+eqTxt+lqTxt,
        schedTone);
    }else{sf.hidden=true}

    health.className='badge '+(bs.length?'badge-success':'badge-outline');
    health.innerHTML='<span class="dot"></span>'+(bs.length?(okN+' 在线'):'无在线执行端');
    sideDot.className='dot '+(bs.length?'ok':'');
    sideText.textContent=bs.length?(okN+' / '+total+' 在线'):'无在线执行端';
    refreshAt.textContent=fmtTime(st&&st.ts);
    ver.textContent=(st&&st.version)||'bridge';

    LAST_ONLINE=online; LAST_OFFLINE=offline; LAST_TOTAL=total;
    renderGrid();

    var qhtml=queuePanel(st&&st.queue)+laneQueuePanel(st&&st.lane_queue)+laneQueueErr(st&&st.lane_queue_err);
    patch(qbox,qhtml);
    var hasQueue=!!qhtml;
    $('#queue').style.display=hasQueue?'':'none';
    var qnav=document.querySelector('.nav-link[data-sec="queue"]');
    if(qnav) qnav.style.display=hasQueue?'':'none';

    // 后端小节标题：在线台数为主，离线台数由折叠区自报（这里只做提示）。
    $('#bksub').innerHTML=total
      ?(bs.length?esc(bs.length+' 个在线后端'+(offline.length?' · 离线 '+offline.length:''))
        :esc('暂无在线执行端'+(offline.length?' · 离线 '+offline.length:'')))
      :'还没有后端';
    var footParts=['<span>bridge dash · '+esc((st&&st.version)||'dev')+'</span>',
      '<span>采集于 '+fmtTime(st&&st.ts)+' · '+(root.dataset.device==='mobile'?'移动端视图':'桌面视图')+'</span>'];
    if(st&&st.history_err) footParts.push('<span class="bad">趋势落盘失败：'+esc(st.history_err)+'</span>');
    foot.innerHTML=footParts.join('');
    document.title='bridge · 后端面板';
    PINS=(st&&st.pins)||{};
    applyMe(st&&st.me);
    renderRelay(st&&st.relay);
    renderRegistry(st&&st.registry);
    renderTasks(st);
    // 放置规则的目标仍是 backends.json 的后端名：动态卡片不参与拖拽。
    renderPlaceTargets(bs.filter(function(b){return !b.kind}));
    if(!sectionsReady){sectionsReady=true;refreshSections()}
    spy();
    decorateTables(document);
    handleManifestReturn();
  }

  // applyMe 根据后端下发的身份控制写操作与管理入口的可见性。
  function applyMe(me){
    ME=me||ME;
    var showLogs=!!ME.logs_on;
    var showAdmin=!!(ME.admin_on&&ME.is_admin);
    var showSess=!!ME.sessions_on;
    var showRelay=!!ME.relay_on;
    var showSettings=!!(ME.settings_on&&ME.is_admin);
    var showAgents=!!ME.agents_on;
    var showCreds=!!(ME.creds_on&&ME.is_admin);
    var showExecutor=!!(ME.executor_on&&ME.is_admin);
    var db=$('#deviceBar'); if(db) db.hidden=!(ME.is_admin&&ME.devices_on);
    var pb=$('#placeBar'); if(pb) pb.hidden=!(showSess&&ME.placement_on);
    var nl=$('#navLogs'), na=$('#navAdmin'), ns=$('#navSessions'), nf=$('#navFailures'), nr=$('#navRelay'), nst=$('#navSettings'), nag=$('#navAgents'), nex=$('#navExecutor'), ncr=$('#navCreds');
    if(nl) nl.hidden=!showLogs;
    if(na) na.hidden=!showAdmin;
    if(ns) ns.hidden=!showSess;
    if(nf) nf.hidden=!showSess;
    if(nr) nr.hidden=!showRelay;
    if(nst) nst.hidden=!showSettings;
    if(nag) nag.hidden=!showAgents;
    if(nex) nex.hidden=!showExecutor;
    if(ncr) ncr.hidden=!showCreds;
    var secLogs=$('#logs'), secAdmin=$('#admin'), secSess=$('#sessions'), secFail=$('#failures'), secRelay=$('#relay'), secSettings=$('#settings'), secAgents=$('#agents'), secExec=$('#executor'), secCreds=$('#creds');
    if(secLogs) secLogs.hidden=!showLogs;
    if(secAdmin) secAdmin.hidden=!showAdmin;
    if(secSess) secSess.hidden=!showSess;
    if(secFail) secFail.hidden=!showSess;
    if(secRelay) secRelay.hidden=!showRelay;
    if(secSettings) secSettings.hidden=!showSettings;
    if(secAgents) secAgents.hidden=!showAgents;
    if(secExec) secExec.hidden=!showExecutor;
    if(secCreds) secCreds.hidden=!showCreds;
    // viewer 隐藏所有 kill 按钮。
    document.querySelectorAll('.kill').forEach(function(b){b.hidden=!ME.is_admin});
    // 账号管理表单仅 admin 可见。
    var sa=$('#logSourcesAdmin');
    if(sa) sa.hidden=!ME.is_admin;
    refreshSections();
  }

  function refreshSections(){
    sections=Array.prototype.slice.call(document.querySelectorAll('section.view'));
  }

  /* ---------- Relay 域启停 ---------- */
  function renderRelay(relay){
    var box=$('#relayGroups'), sub=$('#relaysub');
    if(!box) return;
    if(!relay){
      box.innerHTML='<div class="tl-muted">未配置 relay 控制/状态文件</div>';
      if(sub) sub.textContent='';
      return;
    }
    var groups=relay.groups||[];
    if(sub){
      var bits=[];
      bits.push(groups.length+' 个域');
      if(relay.stale) bits.push('relay 状态过期');
      if(relay.error) bits.push(relay.error);
      sub.textContent=bits.join(' · ');
    }
    if(!groups.length){
      box.innerHTML='<div class="tl-muted">relay 尚未上报任何域（状态文件：'+esc(relay.status_path||'—')+'）</div>';
      return;
    }
    box.innerHTML=groups.map(function(g){
      var want=g.desired?'<span class="state-pill state-running">期望启用</span>':'<span class="state-pill state-failed">期望停用</span>';
      var actual=g.stale?'<span class="badge badge-xs badge-outline">未上报</span>':
        (g.enabled?'<span class="state-pill state-success">已启用</span>':'<span class="state-pill state-failed">已停用</span>');
      var pending=g.pending?'<span class="badge badge-xs badge-outline">待应用</span>':'';
      var btn=ME.is_admin?'<button class="btn small" data-relay-toggle="'+esc(g.id)+'" data-next="'+(g.desired?'0':'1')+'" type="button">'+(g.desired?'停用':'启用')+'</button>':'';
      return '<div class="src-row">'+
        '<span class="src-name">'+esc(g.id)+'</span>'+
        '<span class="src-path">'+esc(g.listen||'')+'</span>'+
        want+actual+pending+
        '<span class="tl-muted">agent '+esc(g.agents||0)+' · '+esc((g.members||[]).join(', ')||'—')+'</span>'+
        (g.reason?'<span class="tl-muted">'+esc(g.reason)+'</span>':'')+
        (g.reject?'<span class="bad" title="'+esc(g.reject_name||'握手期')+'">注册被拒：'+esc(g.reject)+'</span>':'')+
        (g.error?'<span class="bad">'+esc(g.error)+'</span>':'')+
        (g.backend_states||[]).filter(function(bs){return !bs.listen&&bs.error}).map(function(bs){
          return '<span class="bad" title="'+esc(bs.error)+'">端口 '+esc(bs.name)+'：端口被占用，relay 无法监听</span>';
        }).join('')+
        '<span class="grow"></span>'+btn+'</div>';
    }).join('');
    box.querySelectorAll('[data-relay-toggle]').forEach(function(b){
      b.addEventListener('click',function(){ toggleRelay(b.dataset.relayToggle,b.dataset.next==='1'); });
    });
  }

  /* ---------- 任务历史 ---------- */
  function renderTasks(st){
    var box=$('#taskList'), sub=$('#tasksub');
    if(!box) return;
    var list=(st&&st.tasks)||[];
    var on=!!(st&&st.tasks_on);
    if(sub) sub.textContent=on?(list.length+' 条最近任务'):'未启用（bridge dash -tasks PATH）';
    taskRows=list; taskOn=on;
    renderTaskRows();
  }
  // 任务历史行同样按需渲染：接口一次回上百条，DOM 里只留当前页。
  var TASK_PER=20, taskRows=[], taskOn=false;
  function taskRow(t){
    var code=(t.exit_code===0||t.exit_code)?t.exit_code:'—';
    var dur=t.dur_ms?Math.round(t.dur_ms)+'ms':'—';
    var rss=t.peak_rss_mb?t.peak_rss_mb+'MB':'—';
    var target=esc(t.argv0||t.adapter||'—');
    var bits=['<span class="badge badge-xs badge-outline">'+esc(t.kind||'task')+'</span>',
      '<span class="src-name">'+esc(t.trace||'')+'</span>',
      '<span class="tl-muted">'+esc(t.mode||'')+' · '+esc(t.backend||'')+' · '+target+'</span>',
      '<span class="tl-muted">code '+esc(code)+' · '+dur+' · '+rss+'</span>'];
    if(t.remote_pid) bits.push('<span class="tl-muted">pid '+esc(t.remote_pid)+'</span>');
    if(t.error_code) bits.push('<span class="bad">'+esc(t.error_code)+'</span>');
    else if(t.error) bits.push('<span class="bad">'+esc(String(t.error).slice(0,90))+'</span>');
    return '<div class="src-row">'+bits.join(' ')+'</div>';
  }
  function renderTaskRows(){
    var box=$('#taskList');
    if(!box) return;
    if(!taskOn){
      box.innerHTML='<div class="tl-muted">未配置任务历史文件；bridge exec / acp-remote 默认写入 tasks.jsonl。</div>';
      return;
    }
    if(!taskRows.length){
      box.innerHTML='<div class="tl-muted">暂无任务记录</div>';
      return;
    }
    var pg=pageSlice('tasks',taskRows,TASK_PER);
    box.innerHTML=pagerHtml('tasks',pg,'条任务')+pg.items.map(taskRow).join('');
  }
  RERENDER.tasks=renderTaskRows;

  async function loadTasks(){
    try{
      var r=await fetch('api/tasks?n=50',{cache:'no-store'});
      var v=await r.json();
      if(!r.ok) throw new Error(v.error||('HTTP '+r.status));
      renderTasks({tasks:v.tasks||[],tasks_on:!!v.enabled});
      var sub=$('#tasksub');
      if(sub&&v.err) sub.textContent='读取失败：'+v.err;
    }catch(e){
      var box=$('#taskList');
      if(box) box.innerHTML='<div class="bad">任务历史读取失败：'+esc(e&&e.message?e.message:e)+'</div>';
    }
  }

  /* ---------- 注册表摘要新鲜度/对账 ---------- */
  function renderRegistry(reg){
    var box=$('#registryInfo');
    if(!box) return;
    // 未配置时不占位（老部署没有 executors.json，别留一条空提示）。
    box.hidden=!reg;
    if(!reg) return;
    var bits=[];
    bits.push('文件：'+esc(reg.path||'—'));
    bits.push(reg.updated?('更新于 '+fmtAge(reg.age_s)):'无 updated 时间戳');
    if(reg.stale) bits.push('<span class="bad">已过期：面板按 executors/ + backends.json + relay 上报合成，摘要不再作事实来源</span>');
    else bits.push('<span class="ok">新鲜</span>');
    if(reg.pruned&&reg.pruned.length){
      bits.push('本轮对账清理 '+reg.pruned.length+' 条（'+esc(reg.pruned.map(function(p){return p.name+'：'+p.reason}).join('；'))+'）');
    }else{
      bits.push('本轮无残留条目');
    }
    if(reg.err) bits.push('<span class="bad">'+esc(reg.err)+'</span>');
    box.innerHTML='<div class="card-meta"><span>'+bits.join(' · ')+'</span></div>';
  }

  async function toggleRelay(id,enabled){
    if(!confirm((enabled?'启用':'停用')+' relay 域 '+id+'？'+
      (enabled?' 启用后执行端会按退避重连。':' 停用会拒绝新注册并断开该域已挂载的执行端。'))) return;
    try{
      var r=await fetch('api/relay/groups',{
        method:'POST',
        headers:{'Content-Type':'application/json','X-Bridge-Dash':'1'},
        body:JSON.stringify({id:id,enabled:enabled,reason:enabled?'panel enable':'panel disable'})
      });
      var v=await r.json();
      if(!r.ok) throw new Error(v.error||('HTTP '+r.status));
      toast((enabled?'已提交启用 ':'已提交停用 ')+id,'success');
      renderRelay(v);
      setTimeout(tick,800);
    }catch(e){
      toast('操作失败：'+(e&&e.message?e.message:e),'danger');
    }
  }

  var timer=null,fails=0,inflight=false,spyTick=false,lastActiveSec='',SHOW_HIDDEN=false;
  // 事件化推送（阶段 4）：lastState 保存最近一份全量快照，stateRev 是它的
  // 结构性状态版本。轮询带上 rev，服务端状态未变时只回增量（unchanged:true），
  // 客户端把增量合进 lastState 再重绘——曲线仍然每轮刷新，全量不再重发。
  var lastState=null,stateRev=0;
  function applyDelta(s,d){
    if(!s) return;
    if(d.ts) s.ts=d.ts;
    if(d.queue) s.queue=d.queue;
    if(d.providers) s.providers=d.providers;
    ['overview','data_sources','session_registry','session_transcripts','session_reconcile','codeg_connections'].forEach(function(k){
      if(k in d) s[k]=d[k];
    });
    if(d.sched_live&&s.sched){
      var sl=d.sched_live;
      ['working_mb','headroom_mb','mem_avail_mb','pressure_full10','local_cli','local_adapters'].forEach(function(k){
        if(sl[k]!==undefined) s.sched[k]=sl[k];
      });
    }
    if(d.relay_live&&s.relay){
      var rl=d.relay_live;
      s.relay.updated=rl.updated;s.relay.stale=rl.stale;
      (s.relay.groups||[]).forEach(function(g){
        if(rl.group_updated&&Object.hasOwn(rl.group_updated,g.id)) g.updated=rl.group_updated[g.id];
      });
    }
    var by={};(s.backends||[]).forEach(function(b){by[b.name]=b});
    (d.backends||[]).forEach(function(m){
      var b=by[m.name]; if(!b) return;
      ['ok','online','latency_ms','active','sessions','max_jobs','max_sessions','session_idle_s',
       'note','err','probe_ok','free_sessions','serviceable','last_seen_at','updated','offline_for_s',
       'state','state_text','probe_err','profile_age_s','load1','cpu','mem_total_mb',
       'mem_avail_mb','mem_pct','remaining_s','procs_total','probe_ts'].forEach(function(k){
        if(m[k]!==undefined) b[k]=m[k];
      });
      if(m.sys_ok!==undefined&&b.sys){
        b.sys.ok=m.sys_ok;b.sys.mem_used_pct=m.mem_used_pct;b.sys.swap_used_mb=m.swap_used_mb;
        b.sys.load1=m.sys_load1;b.sys.load5=m.sys_load5;b.sys.cpu=m.sys_cpu;
        b.sys.disk_used_pct=m.disk_used_pct;b.sys.home_free_mb=m.home_free_mb;b.sys.procs=m.sys_procs;
      }
      // 本轮真采过样本才补趋势点，避免同一秒两个点（探活分级的慢档）。
      if(m.fresh&&b.sys&&b.sys.ok){
        var h=b.history||(b.history=[]);
        h.push({ts:m.probe_ts,mem:m.mem_used_pct,swap:m.swap_used_mb,load:m.sys_load1,procs:m.sys_procs});
        if(h.length>90) h.splice(0,h.length-90);
      }
    });
  }
  function schedule(ms){
    clearTimeout(timer);
    if(document.hidden) return;
    timer=setTimeout(tick,ms);
  }
  async function tick(){
    if(inflight) return;
    clearTimeout(timer);
    inflight=true;
    var btn=$('#refresh');
    if(btn){btn.disabled=true;btn.classList.add('spin')}
    try{
      var r=await fetch('api/state'+(stateRev?('?rev='+stateRev):''),{cache:'no-store'});
      if(!r.ok) throw new Error('HTTP '+r.status);
      var st=await r.json();
      if(st&&st.unchanged){
        // 状态没变：服务端只回增量。手上没有全量快照时不猜，立刻重拉全量。
        if(lastState){applyDelta(lastState,st);st=lastState;}
        else{stateRev=0;schedule(50);return}
      }else{
        lastState=st;
        stateRev=Number(st.rev)||0;
      }
      fails=0;
      notice.hidden=true;
      render(st);
      loadLedger();
      // 按当前滚动到的区块加载。页面是长滚动而非切 tab，不能用
      // querySelector(':not([hidden])')（那永远命中第一个可见区块）。
      // 日志由“自动刷新”开关控制，不再每 5s 无条件请求一次。
      if(ME.logs_on&&!logSources.length) loadLogSources();
      var activeSec=currentSection();
      setActiveSection(activeSec);
      if(activeSec==='sessions') loadSessions();
      else if(activeSec==='failures') loadFailures();
      else if(activeSec==='tasks') loadTasks();
      else if(activeSec==='admin'){loadAdmin();loadAudit()}
      else if(activeSec==='settings') loadSettings();
      else if(activeSec==='executor') loadExecutor();
      schedule(10000);
    }catch(e){
      fails++;
      if(fails>1){
        notice.hidden=false;
        noticeText.textContent='拉取面板数据失败：'+(e&&e.message?e.message:'网络错误')+'（已重试 '+fails+' 次）';
        foot.innerHTML='<span>bridge dash</span><span class="bad">拉取失败 · 10s 后重试</span>';
      }
      schedule(fails===1?1200:10000);
    }finally{
      inflight=false;
      if(btn){btn.disabled=false;btn.classList.remove('spin')}
    }
  }

  function showNotice(msg){
    notice.hidden=false;
    noticeText.textContent=msg;
  }

  var toastTimer=null;
  function toast(msg,t){
    toastEl.className='toast show'+(t?' '+t:'');
    toastEl.innerHTML='<span class="dot"></span><span>'+esc(msg)+'</span>';
    clearTimeout(toastTimer);
    toastTimer=setTimeout(function(){toastEl.className='toast'},4000);
  }

  /* ---------- 术语 / 滚动位置高亮 ---------- */
  // currentSection 返回视口内当前所在的区块（与 spy 的高亮逻辑一致）。
  function currentSection(){
    var shown=sections.filter(function(s){return s.offsetParent!==null});
    if(!shown.length) return '';
    var y=content.scrollTop+72, cur=shown[0];
    shown.forEach(function(s){
      if(s.offsetTop-content.offsetTop<=y) cur=s;
    });
    if(content.scrollTop+content.clientHeight>=content.scrollHeight-4) cur=shown[shown.length-1];
    return cur.id;
  }
  // setActiveSection 只在区块变化时触发加载，避免每 5s 对离开的区块发请求。
  function setActiveSection(id){
    if(!id||id===lastActiveSec) return;
    lastActiveSec=id;
    if(id==='logs'){
      loadLogSources();
      if($('#logAuto')&&$('#logAuto').checked) logAuto(true);
    }else{
      logAuto(false);
    }
    if(id==='agents') loadAgents();
    if(id==='executor') loadExecutor();
    if(id==='creds') loadCreds();
  }
  function spy(){
    spyTick=false;
    var id=currentSection();
    if(!id) return;
    setActiveSection(id);
    document.querySelectorAll('.nav-link').forEach(function(a){
      var on=a.dataset.sec===id;
      a.classList.toggle('is-active',on);
      if(on) a.setAttribute('aria-current','page');
      else a.removeAttribute('aria-current');
    });
    pageTitle.textContent=names[id]||'概览';
  }
  content.addEventListener('scroll',function(){
    if(spyTick) return;
    spyTick=true;
    requestAnimationFrame(spy);
  },{passive:true});

  /* ---------- 主题 ---------- */
  var THEME_KEY='bridge.dash.theme';
  var mq=matchMedia('(prefers-color-scheme: dark)');
  var themePref='system';
  try{
    var saved=localStorage.getItem(THEME_KEY);
    if(saved==='light'||saved==='dark'||saved==='system') themePref=saved;
  }catch(e){}
  var themeBtn=$('#themeBtn'),themeMenu=$('#themeMenu');
  function resolved(){return themePref==='system'?(mq.matches?'dark':'light'):themePref}
  function applyTheme(){
    var t=resolved();
    root.dataset.theme=t;
    var meta=document.querySelector('meta[name=theme-color]');
    if(meta) meta.content=t==='dark'?'#202020':'#ffffff';
    themeBtn.innerHTML=themePref==='system'?IC.monitor:(themePref==='dark'?IC.moon:IC.sun);
    themeBtn.title='外观：'+(themePref==='system'?'跟随系统':themePref==='dark'?'深色':'浅色');
    themeMenu.querySelectorAll('[data-theme]').forEach(function(b){
      b.setAttribute('aria-checked',String(b.dataset.theme===themePref));
    });
  }
  applyTheme();
  mq.addEventListener('change',function(){if(themePref==='system') applyTheme()});

  function closeMenu(focus){
    themeMenu.hidden=true;
    themeBtn.setAttribute('aria-expanded','false');
    if(focus) themeBtn.focus();
  }
  themeBtn.addEventListener('click',function(e){
    e.stopPropagation();
    var open=themeMenu.hidden;
    themeMenu.hidden=!open;
    themeBtn.setAttribute('aria-expanded',String(open));
    if(open){
      var cur=themeMenu.querySelector('[aria-checked=true]');
      if(cur) cur.focus();
    }
  });
  themeMenu.addEventListener('click',function(e){
    var b=e.target.closest('[data-theme]');
    if(!b) return;
    themePref=b.dataset.theme;
    try{localStorage.setItem(THEME_KEY,themePref)}catch(e){}
    applyTheme();
    closeMenu(true);
  });
  themeMenu.addEventListener('keydown',function(e){
    var items=Array.prototype.slice.call(themeMenu.querySelectorAll('button'));
    var i=items.indexOf(document.activeElement);
    if(e.key==='ArrowDown'||e.key==='ArrowUp'){
      e.preventDefault();
      i=(i+(e.key==='ArrowDown'?1:items.length-1))%items.length;
      items[i].focus();
    }else if(e.key==='Home'||e.key==='End'){
      e.preventDefault();
      items[e.key==='Home'?0:items.length-1].focus();
    }
  });
  document.addEventListener('click',function(e){
    if(!themeMenu.hidden&&!themeMenu.contains(e.target)&&!themeBtn.contains(e.target)) closeMenu(false);
  });

  /* ---------- 侧栏折叠 / 抽屉 ---------- */
  var NAV_KEY='bridge.dash.sidebar',sideToggle=$('#sideToggle');
  function setCollapsed(v,save){
    shell.classList.toggle('is-collapsed',v);
    sideToggle.innerHTML=v?IC.chevR:IC.chevL;
    var label=v?'展开导航':'收起导航';
    sideToggle.title=label;
    sideToggle.setAttribute('aria-label',label);
    sideToggle.setAttribute('aria-expanded',String(!v));
    if(save) try{localStorage.setItem(NAV_KEY,v?'1':'0')}catch(e){}
  }
  var collapsed=false;
  try{collapsed=localStorage.getItem(NAV_KEY)==='1'}catch(e){}
  setCollapsed(collapsed,false);
  sideToggle.addEventListener('click',function(){
    setCollapsed(!shell.classList.contains('is-collapsed'),true);
  });

  function setNav(open,focusBack){
    document.body.classList.toggle('nav-open',open);
    burger.setAttribute('aria-expanded',String(open));
    if(open){
      var a=sidebar.querySelector('.nav-link');
      if(a) a.focus();
    }else if(focusBack){
      burger.focus();
    }
  }
  burger.addEventListener('click',function(){setNav(true,false)});
  scrim.addEventListener('click',function(){setNav(false,true)});
  sidebar.querySelectorAll('.nav-link,.brand').forEach(function(a){
    a.addEventListener('click',function(){setNav(false,false)});
  });

  document.addEventListener('keydown',function(e){
    if(e.key!=='Escape') return;
    if(!modal.hidden){closeModal();return}
    if(!themeMenu.hidden){closeMenu(true);return}
    if(document.body.classList.contains('nav-open')) setNav(false,true);
  });

  /* ---------- 设备管理（添加 / 删除 / 隐藏） ---------- */
  var devLastFocus=null;
  var devRootsName=null;
  function openDevModal(){
    devRootsName=null;
    devLastFocus=document.activeElement;
    $('#devTitle').textContent='添加设备';
    $('#devBody').innerHTML=
      '<p class="dialog-hint">注册码一次性有效，默认 15 分钟；明文只显示一次。</p>'+
      '<div class="dev-form">'+
      '<label>设备名<input id="devName" autocomplete="off" placeholder="如 edge-hk-01"></label>'+
      '<label>provider<input id="devProvider" autocomplete="off" placeholder="provider 名（可选）"></label>'+
      '<label>profile<select id="devProfile"><option value="vm-systemd">vm-systemd</option><option value="docker">docker</option><option value="kernel-blocking">kernel-blocking</option><option value="windows">windows</option></select></label>'+
      '<label>并发<input id="devConc" type="number" min="1" max="64" value="2"></label>'+
      '<label>agents<input id="devAgents" autocomplete="off" value="pi,claude,codex"></label>'+
      '<label>有效期（分钟）<input id="devTTL" type="number" min="1" max="60" value="15"></label>'+
      '<label class="wide">挂载 roots<input id="devRoots" autocomplete="off" placeholder="绝对路径，逗号分隔（留空默认）"></label>'+
      '</div>';
    $('#devOk').textContent='生成注册码';
    $('#devOk').disabled=false;
    $('#devOk').hidden=false;
    devModal.hidden=false;
    document.body.classList.add('modal-open');
    setTimeout(function(){var n=$('#devName');if(n)n.focus()},30);
  }
  function openRootsModal(name,roots){
    devLastFocus=document.activeElement;
    devRootsName=name;
    $('#devTitle').textContent=name;
    $('#devBody').innerHTML='<div class="dev-form"><label class="wide">挂载 roots<input id="devRootsEdit" autocomplete="off" value="'+esc(roots||'')+'"></label></div>';
    $('#devOk').textContent='保存';
    $('#devOk').disabled=false;
    $('#devOk').hidden=false;
    devModal.hidden=false;
    document.body.classList.add('modal-open');
    setTimeout(function(){var n=$('#devRootsEdit');if(n){n.focus();n.select()}},30);
  }
  function closeDevModal(){
    devRootsName=null;
    devModal.hidden=true;
    document.body.classList.remove('modal-open');
    if(devLastFocus&&document.contains(devLastFocus)) devLastFocus.focus();
    devLastFocus=null;
  }
  function devicesOn(){return !!(ME.is_admin&&ME.devices_on)}
  var enrollStateLabel={fresh:'待兑换',used:'已使用',expired:'已过期',revoked:'已撤销'};
  async function openEnrollList(){
    devRootsName=null;
    devLastFocus=document.activeElement;
    $('#devTitle').textContent='注册码';
    $('#devOk').hidden=true;
    $('#devBody').innerHTML='<p class="dialog-hint">加载中…</p>';
    devModal.hidden=false;
    document.body.classList.add('modal-open');
    try{
      var r=await fetch('api/devices/enroll/list',{cache:'no-store',headers:{'X-Bridge-Dash':'1'}});
      var j=await r.json();
      if(!r.ok||!j.ok) throw new Error(j.error||('HTTP '+r.status));
      var rows=(j.codes||[]).map(function(c){
        var can=c.state==='fresh';
        return '<div class="src-row"><div><b>'+esc(c.name)+'</b> '+
          badge(enrollStateLabel[c.state]||c.state,can?'badge-ok':'badge-outline',false)+
          '<div class="dialog-hint">'+esc(c.provider||'-')+' · '+esc(c.profile||'-')+' · 到期 '+esc(fmtTime(c.expires_at))+(c.roots&&c.roots.length?' · '+esc(c.roots.join(',')):'')+'</div></div>'+
          (can?'<button class="btn danger mini-btn" type="button" data-enroll-revoke="'+esc(c.id)+'" data-enroll-name="'+esc(c.name)+'">撤销</button>':'')+
          '</div>';
      }).join('');
      $('#devBody').innerHTML='<p class="dialog-hint">明文码只在生成时显示一次；这里只列状态。</p>'+
        (rows||'<p class="dialog-hint">暂无注册码。</p>');
    }catch(err){
      $('#devBody').innerHTML='<p class="dialog-hint">加载失败：'+esc(err.message||String(err))+'</p>';
    }
  }
  async function refreshAll(){
    try{
      var r=await fetch('api/state?full=1',{cache:'no-store'});
      if(!r.ok) return;
      var st=await r.json();
      lastState=st; stateRev=Number(st.rev)||0; render(st);
    }catch(e){}
  }
  function deviceCommandPanel(res){
    var cmds=res.commands||[];
    var tabs=cmds.map(function(c,i){return '<button class="btn small" type="button" data-cmd-tab="'+i+'" aria-selected="'+(i===0?'true':'false')+'">'+esc(c.label)+'</button>'}).join('');
    var panes=cmds.map(function(c,i){
      return '<div data-cmd-pane="'+i+'"'+(i?' hidden':'')+'>'+
        '<div class="dev-code" id="devCmd'+i+'">'+esc(c.command)+'</div>'+
        '<p class="dialog-hint">'+esc(c.note||'')+'</p>'+
        '<button class="btn small" type="button" data-copy-cmd="'+i+'">复制命令</button></div>';
    }).join('');
    return '<p class="dialog-hint">设备 <b>'+esc(res.name)+'</b> 的注册码（只显示这一次）：</p>'+
      '<div class="dev-code">'+esc(res.code)+'</div>'+
      '<p class="dialog-hint">有效期至 '+esc(fmtTime(res.expires_at))+'。在设备上执行对应命令；兑换后卡片会在刷新周期内出现。</p>'+
      '<div class="dev-tabs">'+tabs+'</div>'+panes;
  }
  document.addEventListener('click',async function(e){
    if(e.target.closest('#addDevice')){openDevModal();return}
    if(e.target.closest('#enrollList')){openEnrollList();return}
    var rv=e.target.closest('[data-enroll-revoke]');
    if(rv){
      var rid=rv.getAttribute('data-enroll-revoke'), rname=rv.getAttribute('data-enroll-name')||rid;
      if(!confirm('撤销注册码 '+rname+'？撤销后设备无法再用它兑换。')) return;
      rv.disabled=true;
      try{
        var rr=await postDash('api/devices/enroll/revoke',{id:rid});
        var rj=await rr.json();
        if(rj.ok){toast('已撤销','success');openEnrollList()}else toast(rj.error||'撤销失败','danger');
      }catch(err){toast('请求失败','danger')}
      rv.disabled=false;
      return;
    }
    var rb=e.target.closest('[data-dev-roots]');
    if(rb){openRootsModal(rb.getAttribute('data-dev-roots'),rb.getAttribute('data-roots')||'');return}
    if(e.target.closest('#devCancel')||e.target.closest('#devClose')){closeDevModal();return}
    var tab=e.target.closest('[data-cmd-tab]');
    if(tab){
      var i=tab.getAttribute('data-cmd-tab');
      document.querySelectorAll('[data-cmd-tab]').forEach(function(b){b.setAttribute('aria-selected',b===tab?'true':'false')});
      document.querySelectorAll('[data-cmd-pane]').forEach(function(p){p.hidden=p.getAttribute('data-cmd-pane')!==i});
      return;
    }
    var cp=e.target.closest('[data-copy-cmd]');
    if(cp){
      var idx=cp.getAttribute('data-copy-cmd'), el=$('#devCmd'+idx);
      var txt=el?el.textContent:'';
      try{await navigator.clipboard.writeText(txt);toast('命令已复制','success')}
      catch(err){toast('复制失败，请手动选择','danger')}
      return;
    }
    var hb=e.target.closest('[data-dev-hide]');
    if(hb){
      var hn=hb.getAttribute('data-dev-hide'), hid=hb.getAttribute('data-hidden')!=='1';
      hb.disabled=true;
      try{
        var hr=await postDash('api/devices/hidden',{name:hn,hidden:hid});
        var hj=await hr.json();
        if(hj.ok){toast(hid?'已隐藏（仍参与调度）':'已取消隐藏','success');await refreshAll()}
        else toast(hj.error||'操作失败','danger');
      }catch(err){toast('请求失败','danger')}
      hb.disabled=false;
      return;
    }
    var db=e.target.closest('[data-dev-del]');
    if(db){
      var dn=db.getAttribute('data-dev-del'), force=db.getAttribute('data-force')==='1';
      var msg=force?('仍有会话在运行。强制删除 '+dn+' 会立即断开这些会话，确定继续？'):('删除设备 '+dn+'？将排空并停止新会话，然后删除策略、注销后端并吊销 token。此操作不可撤销。');
      if(!confirm(msg)) return;
      if(force&&!confirm('再次确认：立即强制删除 '+dn+'？')) return;
      db.disabled=true;
      try{
        var dr=await postDash('api/devices/delete',{name:dn,force:force});
        var dj=await dr.json();
        if(dj.ok){toast(force?'已提交强制删除':'已开始排空删除','success');await refreshAll()}
        else toast(dj.error||'删除失败','danger');
      }catch(err){toast('请求失败','danger')}
      db.disabled=false;
      return;
    }
  });
  $('#devOk').addEventListener('click',async function(){
    var ok=$('#devOk');
    if(ok.textContent==='完成'){closeDevModal();return}
    if(devRootsName){
      var rname=devRootsName;
      var rroots=(($('#devRootsEdit')&&$('#devRootsEdit').value)||'').split(',').map(function(x){return x.trim()}).filter(Boolean);
      if(!rroots.length){toast('至少填一个挂载路径','danger');return}
      ok.disabled=true;ok.textContent='保存中…';
      try{
        var rr=await postDash('api/devices/roots',{name:rname,roots:rroots});
        var rj=await rr.json();
        if(rr.ok&&rj.ok){closeDevModal();toast('已保存','success');await refreshAll()}
        else{toast(rj.error||'保存失败','danger');ok.disabled=false;ok.textContent='保存'}
      }catch(err){toast('请求失败','danger');ok.disabled=false;ok.textContent='保存'}
      return;
    }
    var name=($('#devName')&&$('#devName').value||'').trim().toLowerCase();
    var provider=($('#devProvider')&&$('#devProvider').value||'').trim().toLowerCase();
    if(!/^[a-z0-9][a-z0-9_-]{0,31}$/.test(name)){toast('设备名只允许小写字母、数字、-、_（不能以符号开头）','danger');return}
    if(provider&&!/^[a-z0-9][a-z0-9_-]{0,31}$/.test(provider)){toast('provider 非法','danger');return}
    var body={name:name,provider:provider,profile:$('#devProfile').value,
      agents:($('#devAgents').value||'').split(',').map(function(x){return x.trim()}).filter(Boolean),
      max_concurrent:Number($('#devConc').value)||0,ttl_minutes:Number($('#devTTL').value)||15,
      roots:($('#devRoots').value||'').split(',').map(function(x){return x.trim()}).filter(Boolean)};
    ok.disabled=true;ok.textContent='生成中…';
    try{
      var r=await postDash('api/devices/enroll',body);
      var j=await r.json();
      if(!r.ok||!j.ok){toast(j.error||('生成失败：HTTP '+r.status),'danger');ok.disabled=false;ok.textContent='生成注册码';return}
      $('#devTitle').textContent='设备注册码';
      $('#devBody').innerHTML=deviceCommandPanel(j);
      ok.textContent='完成';
      ok.disabled=false;
    }catch(err){toast('请求失败','danger');ok.disabled=false;ok.textContent='生成注册码'}
  });
  $('#showHidden').addEventListener('change',function(e){SHOW_HIDDEN=!!e.target.checked;refreshAll()});

  /* ---------- 终止进程 ---------- */
  var pending=null,lastFocus=null;
  function askKill(backend,pid,cmd,trigger){
    pending={backend:backend,pid:pid};
    lastFocus=trigger||null;
    mBody.innerHTML='确定要终止 <b>'+esc(backend)+'</b> 上的进程 <b class="mono">#'+esc(pid)+'</b> 吗？'+
      '<div class="dialog-cmd">'+esc(cmd||'')+'</div>'+
      '<p class="dialog-hint">将发送 SIGTERM，进程有机会自行退出。</p>';
    mOk.disabled=false;
    mOk.textContent='终止进程';
    modal.hidden=false;
    document.body.classList.add('modal-open');
    mCancel.focus();
  }
  function closeModal(){
    modal.hidden=true;
    document.body.classList.remove('modal-open');
    pending=null;
    if(lastFocus&&document.contains(lastFocus)) lastFocus.focus();
    lastFocus=null;
  }
  mCancel.addEventListener('click',closeModal);
  mClose.addEventListener('click',closeModal);
  modal.addEventListener('click',function(e){if(e.target===modal) closeModal()});
  mOk.addEventListener('click',async function(){
    if(!pending) return;
    var p=pending;
    mOk.disabled=true;
    mOk.textContent='正在发送…';
    try{
      var r=await fetch('api/kill',{
        method:'POST',
        headers:{'Content-Type':'application/json','X-Bridge-Dash':'1'},
        body:JSON.stringify({backend:p.backend,pid:p.pid,signal:'TERM'})
      });
      var j={};
      try{j=await r.json()}catch(e){}
      closeModal();
      if(r.ok&&j.ok!==false){
        toast(j.msg||('已向 PID '+p.pid+' 发送 SIGTERM'),'success');
      }else{
        toast(j.error||j.msg||('终止失败：HTTP '+r.status),'danger');
      }
      setTimeout(tick,400);
    }catch(e){
      closeModal();
      toast('请求失败：'+(e&&e.message?e.message:'网络错误'),'danger');
    }
  });

  grid.addEventListener('click',function(e){
    var btn=e.target.closest('.kill');
    if(!btn) return;
    askKill(btn.dataset.b,Number(btn.dataset.p),btn.dataset.cmd,btn);
  });

  /* ---------- 会话生命周期 ---------- */
  var sessFilter='all', failFilter='all';
  var stateLabel={success:'成功',failed:'失败',fallback:'回落本地',running:'运行中',stale:'连接已断开',lost:'失联'};
  var kindTone={START:'info',ROUTE:'info',CONNECT:'info',RESUME:'ok',RETRY:'warn',DISCONNECT:'err',FALLBACK:'err',HEARTBEAT:'info',PLACE:'ok',END:'ok'};
  var sessCache=[], failCache=[];

  function pinLabel(backend){return backend===('local')?'本地（不分流）':backend}
  function sessKey(s){return s.sid?('sid:'+s.sid):(s.cwd?('cwd:'+s.cwd):'')}

  function renderPlaceTargets(bs){
    var box=$('#placeTargets'); if(!box) return;
    if(!ME.placement_on){box.innerHTML='<span class="tl-muted">未配置放置规则文件</span>';return}
    var seen={}, html=[];
    (bs||[]).forEach(function(b){
      var name=b.local?'local':b.name;
      if(seen[name]) return; seen[name]=1;
      html.push('<span class="place-target" data-backend="'+esc(name)+'">'+esc(b.name)+(b.local?'<small>本机</small>':'')+'</span>');
    });
    if(!seen['local']) html.push('<span class="place-target" data-backend="local">本地<small>不分流</small></span>');
    html.push('<span class="place-target" data-backend="">默认<small>清除规则</small></span>');
    box.innerHTML=html.join('');
  }

  function sessCard(s){
    var running=s.state==='running';
    var key=sessKey(s);
    var pin=key?PINS[key]:null;
    var tone=running?'info':s.state==='success'?'ok':(s.state==='failed'||s.state==='lost')?'err':'warn';
    // 心跳不在时间线里逐条刷屏，改为卡片头/脚的"活跃"摘要。
    var events=(s.events||[]).filter(function(e){return e.kind!=='HEARTBEAT'});
    var head='<div class="sess-card-head"><span class="sid">#'+esc(sessionlogShort(s.id))+'</span>'+
      '<span class="state-pill state-'+esc(s.state)+'"><span class="dot '+tone+(running?' pulse':'')+'"></span>'+esc(stateLabel[s.state]||s.state)+'</span></div>';
    var tl=events.map(function(e){
      var t=kindTone[e.kind]||(e.fail?'err':'info');
      var detail=e.backend?esc(e.backend):'';
      if(e.code) detail+=(detail?' · ':'')+'code '+esc(e.code);
      if(e.reason) detail+=(detail?' · ':'')+esc(e.reason);
      return '<li class="tl-item"><span class="tl-dot '+t+'"></span><span class="tl-body">'+
        '<span class="tl-kind">'+esc(sessionlogKindLabel(e.kind))+'</span>'+
        '<span class="tl-when">'+fmtTime(e.ts)+(e.ms!=null?' (+'+dur(e.ms/1000)+')':'')+'</span>'+
        (detail?'<span class="tl-reason">'+detail+'</span>':'')+'</span></li>';
    }).join('');
    if(!tl) tl='<li class="tl-item"><span class="tl-body tl-muted">'+(running?'已连接，等待会话事件…':'无事件')+'</span></li>';
    var bits=[];
    if(s.backend) bits.push('<span>后端 <b>'+esc(s.backend)+'</b></span>');
    if(s.cwd) bits.push('<span>'+esc(s.cwd)+'</span>');
    if(s.retries) bits.push('<span>重试 '+esc(s.retries)+' 次</span>');
    if(s.state==='lost'&&s.reason) bits.push('<span>'+esc(s.reason)+'</span>');
    if(pin) bits.push('<span class="pin-badge">放置 '+esc(pinLabel(pin.backend))+'</span>');
    else if(key&&ME.placement_on) bits.push('<span class="tl-muted">默认选路</span>');
    if(s.duration_s!=null&&s.duration_s>0) bits.push('<span>持续 '+dur(s.duration_s)+'</span>');
    if(running&&s.last_active) bits.push('<span class="tl-live">活跃 '+fmtTime(s.last_active)+'</span>');
    bits.push('<span>开始 '+fmtTime(s.start)+'</span>');
    var foot='<div class="sess-foot">'+bits.join('')+(s.id?'<button class="btn small" type="button" data-share="'+esc(s.id)+'">分享</button>':'')+'</div>';
    var drag=(key&&ME.placement_on)?' draggable="true" data-key="'+esc(key)+'"':'';
    return '<article class="card sess-card'+(running?' sess-running':'')+'"'+drag+'>'+head+'<div class="sess-card-body">'+
      '<ul class="timeline">'+tl+'</ul>'+foot+'</div></article>';
  }

  function renderSessions(){
    var box=$('#sessGrid');
    if(!box) return;
    var list=sessCache.filter(function(s){return sessFilter==='all'||s.state===sessFilter});
    if(!list.length){box.innerHTML='<div class="empty-state"><strong>暂无会话记录</strong><p>有会话经过分流后，这里会显示完整生命周期。</p></div>';return}
    box.innerHTML=list.map(sessCard).join('');
  }

  async function loadSessions(){
    var box=$('#sessGrid');
    if(!box||!ME.sessions_on) return;
    var n=($('#sessN')&&$('#sessN').value)||'100';
    try{
      var r=await fetch('api/sessions?n='+n,{cache:'no-store'});
      var j=await r.json();
      sessCache=(j&&j.sessions)||[];
      var runningN=sessCache.filter(function(s){return s.state==='running'}).length;
      var sub=sessCache.length+' 个会话'+(runningN?' · '+runningN+' 个运行中':'')+(j&&j.err?' · '+esc(j.err):'');
      $('#sesssub').textContent=sub;
      renderSessions();
    }catch(e){box.innerHTML='<div class="empty-state"><strong>加载失败</strong><p>'+esc(e&&e.message?e.message:'网络错误')+'</p></div>'}
  }

  /* ---------- 会话分享（全宽分享页 + downloadBlob） ---------- */
  function downloadBlob(blob,filename){
    var url=URL.createObjectURL(blob);
    var a=document.createElement('a');
    a.href=url; a.download=filename||'share-bundle.json';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function(){URL.revokeObjectURL(url)},1000);
  }
  function shareFilenameFromHeader(cd,id){
    var fallback='share-bundle-'+id+'.json';
    if(!cd) return fallback;
    var star='filename*=';
    var i=cd.indexOf(star);
    if(i>=0){
      var v=cd.slice(i+star.length);
      var q=v.indexOf("'");
      var q2=q>=0?v.indexOf("'",q+1):-1;
      if(q2>=0){
        try{return decodeURIComponent(v.slice(q2+1).split(';')[0])||fallback}catch(e){return fallback}
      }
    }
    var plain='filename="';
    i=cd.indexOf(plain);
    if(i>=0){
      var rest=cd.slice(i+plain.length);
      var end=rest.indexOf('"');
      if(end>0) return rest.slice(0,end);
    }
    var bare='filename=';
    i=cd.indexOf(bare);
    if(i>=0){
      var b=cd.slice(i+bare.length).split(';')[0].trim();
      if(b) return b;
    }
    return fallback;
  }
  async function openShare(id){
    var sec=$('#share'), box=$('#shareBox');
    if(!sec||!box||!id) return;
    sec.hidden=false; refreshSections();
    if(sec.scrollIntoView) sec.scrollIntoView({behavior:'smooth',block:'start'});
    var subEl=$('#sharesub'); if(subEl) subEl.textContent='#'+sessionlogShort(id);
    box.innerHTML='<div class="empty-state"><span class="spinner"></span><strong>加载分享…</strong></div>';
    try{
      var r=await fetch('api/share/'+encodeURIComponent(id),{cache:'no-store'});
      var j=await r.json().catch(function(){return {}});
      if(!r.ok||j.ok===false) throw new Error(j.error||('HTTP '+r.status));
      var sh=j.share||{}, ss=sh.session||{};
      box.innerHTML='<div class="share-meta">'+(ss.state?'<span>状态 <b>'+esc(stateLabel[ss.state]||ss.state)+'</b></span>':'')+(ss.backend?'<span>后端 <b>'+esc(ss.backend)+'</b></span>':'')+(ss.cwd?'<span>'+esc(ss.cwd)+'</span>':'')+'<span>事件 <b>'+esc(ss.events!=null?ss.events:'—')+'</b></span><span>文件 <b>'+esc(sh.filename||'')+'</b></span></div>'+'<div class="share-actions"><button class="btn small" type="button" data-share-download="'+esc(id)+'">下载分享 bundle</button>'+(sh.bundle_url?'<span class="tl-muted">'+esc(sh.bundle_url)+'</span>':'')+'</div>';
    }catch(e){
      box.innerHTML='<div class="empty-state"><strong>分享不可用</strong><p>'+esc(e&&e.message?e.message:'网络错误')+'</p></div>';
      toast('分享加载失败：'+((e&&e.message)||e),'danger');
    }
  }
  async function downloadShareBundle(id){
    try{
      var r=await fetch('api/sessions/'+encodeURIComponent(id)+'/share-bundle',{cache:'no-store'});
      if(!r.ok){
        var j=await r.json().catch(function(){return {}});
        throw new Error(j.error||('HTTP '+r.status));
      }
      var blob=await r.blob();
      downloadBlob(blob,shareFilenameFromHeader(r.headers.get('Content-Disposition'),id));
      toast('分享 bundle 已下载','success');
    }catch(e){toast('下载失败：'+((e&&e.message)||e),'danger')}
  }

  function renderFailures(){
    var box=$('#failList');
    if(!box) return;
    var list=failCache.filter(function(f){return failFilter==='all'||f.kind===failFilter});
    if(!list.length){box.innerHTML='<div class="empty-inline">暂无失败事件</div>';return}
    box.innerHTML=list.map(function(f){
      var bad=f.fail||f.kind==='FALLBACK'||(f.kind==='END'&&f.code);
      return '<div class="qrow"><span class="when mono">'+fmtTime(f.ts)+'</span>'+
        badge(sessionlogKindLabel(f.kind),bad?'badge-danger':'badge-warning',true)+
        '<span class="cmd" title="'+esc(f.reason||'')+'">'+
          (f.backend?'<b>'+esc(f.backend)+'</b> · ':'')+
          esc(f.reason||(f.kind==='END'?('退出码 '+f.code):''))+
          (f.cwd?' · '+esc(f.cwd):'')+'</span>'+
        '<span class="pid">#'+esc(sessionlogShort(f.id))+'</span></div>';
    }).join('');
  }

  async function loadFailures(){
    var box=$('#failList');
    if(!box||!ME.sessions_on) return;
    var n=($('#failN')&&$('#failN').value)||'100';
    try{
      var r=await fetch('api/failures?n='+n,{cache:'no-store'});
      var j=await r.json();
      failCache=(j&&j.failures)||[];
      $('#failsub').textContent=failCache.length+' 条事件';
      renderFailures();
    }catch(e){box.innerHTML='<div class="empty-inline">加载失败: '+esc(e&&e.message?e.message:'网络错误')+'</div>'}
  }

  // 事件类型标签（与后端 sessionlog.KindLabel 对齐）。
  function sessionlogKindLabel(k){
    return ({START:'启动',ROUTE:'分流',CONNECT:'连接',RESUME:'恢复',RETRY:'重试',DISCONNECT:'断连',FALLBACK:'回落本地',HEARTBEAT:'活动',END:'结束'})[k]||k;
  }
  function sessionlogShort(id){return id?String(id).slice(0,12):'—'}

  bindSessionEvents();

  function bindSessionEvents(){
    if($('#sessReload')) $('#sessReload').addEventListener('click',loadSessions);
    document.addEventListener('click',function(e){
      var sb=e.target.closest('[data-share]');
      if(sb){openShare(sb.getAttribute('data-share'));return}
      var db=e.target.closest('[data-share-download]');
      if(db) downloadShareBundle(db.getAttribute('data-share-download'));
    });

    /* ---------- 会话放置：把卡片拖到目标后端 ---------- */
    document.addEventListener('dragstart',function(e){
      var card=e.target.closest('.sess-card');
      if(!card||!card.getAttribute('data-key')) return;
      e.dataTransfer.setData('text/plain',card.getAttribute('data-key'));
      e.dataTransfer.effectAllowed='move';
      card.classList.add('dragging');
    });
    document.addEventListener('dragend',function(e){
      var card=e.target.closest('.sess-card'); if(card) card.classList.remove('dragging');
      document.querySelectorAll('.place-target.over').forEach(function(t){t.classList.remove('over')});
    });
    document.addEventListener('dragover',function(e){
      var t=e.target.closest('.place-target'); if(!t) return;
      e.preventDefault(); t.classList.add('over');
    });
    document.addEventListener('dragleave',function(e){
      var t=e.target.closest('.place-target'); if(t) t.classList.remove('over');
    });
    document.addEventListener('drop',async function(e){
      var t=e.target.closest('.place-target'); if(!t) return;
      e.preventDefault(); t.classList.remove('over');
      var key=e.dataTransfer.getData('text/plain'); if(!key) return;
      var backend=t.getAttribute('data-backend')||'';
      try{
        var r=await fetch('api/placement',{method:'POST',headers:{'Content-Type':'application/json','X-Bridge-Dash':'1'},
          body:JSON.stringify(backend?{op:'set',key:key,backend:backend}:{op:'del',key:key})});
        var j=await r.json();
        if(!r.ok||j.ok===false) throw new Error(j.error||('HTTP '+r.status));
        toast(backend?('已放置到 '+t.textContent+'（下次接续生效）'):'已清除放置规则','success');
        tick(); if(ME.sessions_on) loadSessions();
      }catch(err){toast('放置失败：'+((err&&err.message)||err),'danger')}
    });
    if($('#failReload')) $('#failReload').addEventListener('click',loadFailures);
    if($('#taskReload')) $('#taskReload').addEventListener('click',loadTasks);
    if($('#sessN')) $('#sessN').addEventListener('change',loadSessions);
    if($('#failN')) $('#failN').addEventListener('change',loadFailures);
    document.querySelectorAll('[data-sess-filter]').forEach(function(b){
      b.addEventListener('click',function(){
        sessFilter=b.getAttribute('data-sess-filter');
        document.querySelectorAll('[data-sess-filter]').forEach(function(x){x.classList.toggle('is-active',x===b)});
        renderSessions();
      });
    });
    document.querySelectorAll('[data-fail-filter]').forEach(function(b){
      b.addEventListener('click',function(){
        failFilter=b.getAttribute('data-fail-filter');
        document.querySelectorAll('[data-fail-filter]').forEach(function(x){x.classList.toggle('is-active',x===b)});
        renderFailures();
      });
    });
  }

  /* ---------- 日志 ---------- */
  var logSources=[], logTimer=null;
  function colorLog(html){
    return esc(html).split('\n').map(function(ln){
      var c='';
      if(/\b(error|fatal|panic|ERR|FAIL)\b/i.test(ln)) c='lv-err';
      else if(/\b(warn|warning|WARN)\b/i.test(ln)) c='lv-warn';
      return c?'<span class="'+c+'">'+ln+'</span>':ln;
    }).join('\n');
  }
  async function loadLogSources(){
    var sel=$('#logSource');
    if(!sel) return;
    try{
      var r=await fetch('api/logs/sources',{cache:'no-store'});
      var j=await r.json();
      logSources=(j&&j.sources)||[];
      var prev=sel.value;
      var ok=logSources.filter(function(s){return s.status==='ok'});
      sel.innerHTML=logSources.map(function(s){
        var tail=s.status==='ok'?(' · '+fmtBytes(s.size)+' · '+fmtAge(s.age_s)):' · 缺失';
        return '<option value="'+esc(s.name)+'">'+esc(s.name)+tail+(s.origin==='auto'?' [自动]':'')+'</option>';
      }).join('')||'<option value="">（无日志源）</option>';
      if(prev&&logSources.some(function(s){return s.name===prev})) sel.value=prev;
      else if(ok.length) sel.value=ok[0].name;
      $('#logsub').textContent=ok.length+' / '+logSources.length+' 可用';
      renderLogSourcesAdmin();
      if(currentSection()==='logs') loadLog();
    }catch(e){}
  }
  function renderLogSourcesAdmin(){
    var box=$('#logSourcesAdmin');
    if(!box||!ME.is_admin) return;
    box.innerHTML='<div class="section-bar"><span>管理日志源</span></div>'+
      logSources.map(function(s){
        var origin=s.origin==='auto'?'<span class="badge badge-xs badge-outline">自动发现</span>':'';
        var detail=s.status==='ok'?'<span class="src-path">'+fmtBytes(s.size)+' · '+fmtAge(s.age_s)+'</span>':'';
        return '<div class="src-row"><span class="src-name">'+esc(s.name)+'</span>'+origin+
          '<span class="src-path" title="'+esc(s.path)+'">'+esc(s.path)+'</span>'+
          '<span class="badge badge-xs '+(s.status==='ok'?'badge-success':'badge-danger')+'">'+
          (s.status==='ok'?'正常':'缺失')+'</span>'+detail+
          '<button class="btn danger mini-btn" data-delsrc="'+esc(s.name)+'" type="button">删除</button></div>';
      }).join('')+
      '<div class="src-add">'+
        '<input class="input" id="srcName" placeholder="名称" />'+
        '<input class="input" id="srcPath" placeholder="/绝对路径/文件.log" />'+
        '<button class="btn primary mini-btn" id="srcAdd" type="button">添加</button>'+
      '</div>';
  }
  function logFillSelect(id, vals){
    var el=document.getElementById(id);
    if(!el) return '';
    var keep=el.value||'';
    el.innerHTML='<option value="">全部</option>'+(vals||[]).map(function(v){return '<option value="'+esc(v)+'">'+esc(v)+'</option>'}).join('');
    if(keep&&(vals||[]).indexOf(keep)>=0) el.value=keep;
    return el.value;
  }
  function logEntryLine(e){
    var bits=[];
    if(e.ts) bits.push(esc(fmtTime(e.ts)));
    bits.push(esc(e.level||''));
    if(e.provider) bits.push(esc(e.provider)+(e.inferred?' (inferred)':''));
    if(e.backend) bits.push(esc(e.backend));
    if(e.kind) bits.push(esc(e.kind));
    if(e.event) bits.push(esc(e.event));
    var out='<span class="mono tl-muted">'+bits.join(' · ')+'</span>';
    if(e.session_id) out+=' <span class="mono">sid:'+esc(e.session_id)+'</span>';
    out+=' '+esc(e.msg||'');
    return out;
  }
  async function loadLog(){
    var sel=$('#logSource'), view=$('#logView'), meta=$('#logMeta');
    if(!sel||!view) return;
    var src=sel.value;
    if(!src){view.textContent='（无可用日志源）';if(meta)meta.textContent='';return}
    var lines=$('#logLines')?$('#logLines').value:'200';
    var qs='source='+encodeURIComponent(src)+'&lines='+lines;
    [['logFProvider','provider'],['logFBackend','backend'],['logFEvent','event'],['logFLevel','level']].forEach(function(pair){
      var el=document.getElementById(pair[0]);
      if(el&&el.value) qs+='&'+pair[1]+'='+encodeURIComponent(el.value);
    });
    try{
      var r=await fetch('api/logs?'+qs,{cache:'no-store'});
      var j=await r.json();
      if(meta){
        var bits=[];
        if(j&&j.path) bits.push(j.path);
        if(j&&j.mtime){
          var age=Math.floor(Date.now()/1000)-j.mtime;
          bits.push('写入于 '+fmtTime(j.mtime)+'（'+fmtAge(age)+'）');
        }
        if(j&&j.ok) bits.push((j.lines||[]).length+' 行');
        meta.textContent=bits.join(' · ');
      }
      if(j&&j.ok){
        var f=j.facets||{};
        logFillSelect('logFProvider',f.providers);
        logFillSelect('logFBackend',f.backends);
        logFillSelect('logFEvent',f.events);
        logFillSelect('logFLevel',f.levels);
        var evBox=document.getElementById('logEvents');
        if(evBox){
          var evs=j.events||[];
          evBox.innerHTML=evs.length?('<div class="section-bar"><span>生命周期事件</span></div>'+evs.map(function(e){return '<div class="log-event"><div class="log-line">'+logEntryLine(e)+'</div></div>'}).join('')):'';
        }
        if(Array.isArray(j.entries)){
          view.innerHTML=j.entries.length?j.entries.map(function(e){return '<div class="log-line">'+logEntryLine(e)+'</div>'}).join(''):'（过滤后无匹配日志）';
        }else{
          view.innerHTML=colorLog((j.lines||[]).join('\n'))||'（空文件）';
        }
      }
      else{view.textContent='加载失败：'+((j&&j.error)||'HTTP '+r.status)}
    }catch(e){view.textContent='请求失败：'+(e&&e.message?e.message:'网络错误')}
  }
  function logAuto(on){
    clearTimeout(logTimer);
    if(on) logTimer=setTimeout(function(){loadLog();logAuto(true)},5000);
  }
  if($('#logReload')){
    $('#logReload').addEventListener('click',loadLogSources);
    $('#logSource').addEventListener('change',loadLog);
    ['logFProvider','logFBackend','logFEvent','logFLevel'].forEach(function(id){
      var el=document.getElementById(id);
      if(el) el.addEventListener('change',loadLog);
    });
    $('#logAuto').addEventListener('change',function(e){if(e.target.checked) loadLog(); logAuto(e.target.checked)});
  }
  document.addEventListener('click',async function(e){
    var del=e.target.closest('[data-delsrc]');
    if(del){
      var name=del.getAttribute('data-delsrc');
      if(!confirm('删除日志源 '+name+'？')) return;
      try{
        var r=await postDash('api/logs/sources',{op:'remove',name:name});
        var j=await r.json();
        if(j.ok){toast('已删除','success');loadLogSources()}
        else toast(j.error||'删除失败','danger');
      }catch(err){toast('请求失败','danger')}
      return;
    }
    if(e.target.closest('#srcAdd')){
      var n=$('#srcName'), pth=$('#srcPath');
      if(!n||!pth||!n.value||!pth.value){toast('请填名称与路径','danger');return}
      try{
        var r=await postDash('api/logs/sources',{op:'add',name:n.value,path:pth.value});
        var j=await r.json();
        if(j.ok){toast('已添加','success');loadLogSources()}
        else toast(j.error||'添加失败','danger');
      }catch(err){toast('请求失败','danger')}
    }
  });

  /* ---------- 管理 ---------- */
  async function loadAdmin(){
    if(!ME.is_admin) return;
    try{
      var r=await fetch('api/admin/users',{cache:'no-store'});
      var j=await r.json();
      var box=$('#adminUsers');
      if(!j.ok){box.innerHTML='<div class="notice danger">'+esc(j.error||'加载失败')+'</div>';return}
      if(!j.enabled){box.innerHTML='<div class="notice warning">未启用账号文件（服务未配置 -admin-file），当前使用 -auth 单账号。</div>';$('#adminsub').textContent='单账号模式';return}
      $('#adminsub').textContent=j.users.length+' 个账号';
      box.innerHTML=j.users.map(function(u){
        var role=u.role==='admin'?'role-admin':'role-viewer';
        return '<div class="user-row"><span class="u-name">'+esc(u.user)+'</span>'+
          '<span class="role-pill '+role+'">'+esc(u.role)+'</span>'+
          '<button class="btn mini-btn" data-role="'+esc(u.user)+'" data-val="'+(u.role==='admin'?'viewer':'admin')+'" type="button">'+
          (u.role==='admin'?'降为 viewer':'升为 admin')+'</button>'+
          '<button class="btn mini-btn" data-passwd="'+esc(u.user)+'" type="button">改密</button>'+
          '<button class="btn danger mini-btn" data-deluser="'+esc(u.user)+'" type="button">删除</button></div>';
      }).join('')+
      '<div class="src-add">'+
        '<input class="input" id="newUser" placeholder="新用户名" />'+
        '<input class="input" id="newPass" type="password" placeholder="密码" />'+
        '<select class="input" id="newRole"><option value="viewer">viewer</option><option value="admin">admin</option></select>'+
        '<button class="btn primary mini-btn" id="userAdd" type="button">添加</button>'+
      '</div>';
    }catch(e){}
  }
  async function loadAudit(){
    if(!ME.is_admin) return;
    try{
      var r=await fetch('api/admin/audit?n=50',{cache:'no-store'});
      var j=await r.json();
      var box=$('#adminAudit');
      var es=(j&&j.entries)||[];
      box.innerHTML=es.length?es.map(function(e){
        return '<div class="audit-row"><span class="a-ts">'+fmtTime(e.ts)+'</span>'+
          '<span>'+esc(e.user)+'</span>'+
          '<span class="a-act">'+esc(e.action)+'</span>'+
          '<span>'+esc(e.target||'')+'</span>'+
          '<span class="a-ok '+(e.ok?'':'bad')+'">'+(e.ok?'OK':'FAIL')+'</span>'+
          (e.reason?'<span class="bad">'+esc(e.reason)+'</span>':'')+'</div>';
      }).join(''):'（暂无审计记录）';
    }catch(e){}
  }
  function postDash(url,body){
    return fetch(url,{method:'POST',headers:{'Content-Type':'application/json','X-Bridge-Dash':'1'},body:JSON.stringify(body)});
  }
  // —— 执行端安装：profile / 勾选 / 导入 ——
  var EX={view:null,active:'',dirty:false,version:'',loading:false};
  function execProfile(name){
    var ps=(EX.view&&EX.view.profiles)||[];
    for(var i=0;i<ps.length;i++) if(ps[i].name===name) return ps[i];
    return null;
  }
  function execNotice(id,text,kind){
    var el=$(id); if(!el) return;
    el.className='notice'+(kind?(' '+kind):'');
    el.textContent=text||'';
    el.hidden=!text;
  }
  function execUnitHTML(u,sec,i){
    var tags='';
    if(u.required) tags+='<span class="exec-tag required">必需 · 锁定</span>';
    if(u.source==='overlay') tags+='<span class="exec-tag overlay">overlay</span>';
    if(u.error) tags+='<span class="exec-tag required">'+esc(u.error)+'</span>';
    var desc=u.description||u.manifest||u.dir||'';
    return '<label class="exec-unit">'+
      '<input class="chk" type="checkbox" data-exec-sec="'+sec+'" data-exec-idx="'+i+'"'+(u.enabled?' checked':'')+(u.required?' disabled':'')+'>'+
      '<div class="meta"><div class="headline"><span>'+esc(u.name||'')+'</span>'+tags+'</div>'+
      '<div class="desc">'+esc(desc)+'</div></div></label>';
  }
  function execUnitsHTML(list,sec){
    if(!list||!list.length) return '<div class="tl-muted">（无）</div>';
    return list.map(function(u,i){return execUnitHTML(u,sec,i)}).join('');
  }
  function renderExecutor(){
    var v=EX.view; if(!v) return;
    $('#execPath').textContent=v.config_path||'';
    var st=$('#execStatus');
    st.className='notice'+(v.configured?'':' warning');
    st.textContent=v.configured?'运行时配置':'尚未创建运行时配置，保存后生成';
    st.hidden=false;
    $('#execState').textContent=EX.dirty?'未保存':'已保存';
    $('#execApply').textContent=v.apply_note||'';
    $('#execsub').textContent=(v.profiles||[]).length+' 个 profile';
    var ds=$('#execDefault');
    ds.innerHTML=(v.profiles||[]).map(function(p){
      return '<option value="'+esc(p.name)+'"'+(p.name===v.default_profile?' selected':'')+'>'+esc(p.name)+'</option>';
    }).join('');
    var cf=$('#execCopyFrom');
    cf.innerHTML='<option value="">空白</option>'+(v.profiles||[]).map(function(p){
      return '<option value="'+esc(p.name)+'">'+esc(p.name)+'</option>';
    }).join('');
    $('#execProfiles').innerHTML=(v.profiles||[]).map(function(p){
      return '<button type="button" class="exec-chip'+(p.name===EX.active?' is-active':'')+'" data-exec-profile="'+esc(p.name)+'">'+esc(p.name)+'</button>';
    }).join('');
    var p=execProfile(EX.active);
    if(!p){
      ['#execAgents','#execMCP','#execSkills'].forEach(function(id){$(id).innerHTML='<div class="tl-muted">（无）</div>'});
      return;
    }
    var ag=$('#execAgents');
    ag.innerHTML=execUnitsHTML(p.agents,'agents');
    ag.insertAdjacentHTML('beforeend','<div class="tl-muted" style="margin:8px 0 2px">工件</div>'+execUnitsHTML(p.artifacts,'artifacts'));
    $('#execMCP').innerHTML=execUnitsHTML(p.mcp,'mcp');
    $('#execSkills').innerHTML=execUnitsHTML(p.skills,'skills');
  }
  function execPayload(){
    var profiles={};
    ((EX.view&&EX.view.profiles)||[]).forEach(function(p){
      var o={description:p.description||'',default_model:p.default_model||'',agents:[],artifacts:[],mcp:[],skills:[]};
      ['agents','artifacts','mcp','skills'].forEach(function(sec){
        (p[sec]||[]).forEach(function(u){
          o[sec].push({key:u.key,manifest:u.manifest||'',dir:u.dir||'',present:!!u.present,enabled:!!u.enabled});
        });
      });
      profiles[p.name]=o;
    });
    return {op:'save',expected:EX.version,default_profile:EX.view.default_profile,profiles:profiles};
  }
  async function loadExecutor(force){
    if(!ME.executor_on) return;
    if(EX.loading) return;
    if(EX.dirty&&!force) return;
    EX.loading=true;
    try{
      var r=await fetch('api/executor/config',{cache:'no-store'});
      var j=await r.json();
      if(!r.ok||!j.ok) throw new Error(j.error||('HTTP '+r.status));
      if(EX.dirty&&!force) return;
      EX.view=j; EX.version=j.version||'';
      if(!EX.active||!execProfile(EX.active)){
        EX.active=j.default_profile||((j.profiles&&j.profiles[0]&&j.profiles[0].name)||'');
      }
      renderExecutor();
      var errs=j.errors||[];
      execNotice('#execNotice',errs.join('；'),errs.length?'warning':'');
    }catch(e){
      var st=$('#execStatus');
      st.className='notice danger'; st.hidden=false;
      st.textContent='加载失败：'+(e&&e.message?e.message:e);
    }finally{EX.loading=false}
  }
  async function saveExecutor(){
    if(!EX.view) return;
    var btn=$('#execSave'); btn.disabled=true;
    try{
      var r=await postDash('api/executor/config',execPayload());
      var j=await r.json();
      if(!r.ok||!j.ok){
        var msg=j.error||('HTTP '+r.status);
        if(j.errors&&j.errors.length) msg+='：'+j.errors.join('；');
        throw new Error(msg);
      }
      EX.view=j; EX.version=j.version||''; EX.dirty=false;
      if(!execProfile(EX.active)) EX.active=j.default_profile;
      renderExecutor();
      execNotice('#execNotice','已保存','');
      toast('执行端配置已保存','success');
    }catch(e){
      execNotice('#execNotice',(e&&e.message)?e.message:'保存失败','danger');
      toast('保存失败','danger');
    }finally{btn.disabled=false}
  }
  function createExecutorProfile(){
    var name=($('#execNewName').value||'').trim();
    if(!/^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$/.test(name)){
      execNotice('#execNotice','profile 名只能用小写字母、数字、连字符','danger'); return;
    }
    if(execProfile(name)){execNotice('#execNotice','profile 已存在：'+name,'danger'); return;}
    var src=$('#execCopyFrom').value;
    var from=execProfile(src)||execProfile(EX.view.default_profile)||(EX.view.profiles||[])[0];
    if(!from){execNotice('#execNotice','没有可复制的 profile','danger'); return;}
    var p=JSON.parse(JSON.stringify(from));
    p.name=name;
    p.description=src?('复制自 '+src):'';
    ['agents','artifacts','mcp','skills'].forEach(function(sec){
      (p[sec]||[]).forEach(function(u){
        if(u.required){u.present=true;u.enabled=true;return}
        if(!src){u.present=false;u.enabled=false}
      });
    });
    EX.view.profiles.push(p);
    EX.active=name;
    EX.dirty=true;
    $('#execNewName').value='';
    renderExecutor();
    execNotice('#execNotice','已创建 '+name+'（未保存）','');
  }
  async function importExecutorUnit(){
    var url=($('#execImportURL').value||'').trim();
    if(!url){execNotice('#execImportNotice','缺少安装地址','danger'); return;}
    var btn=$('#execImportBtn'); btn.disabled=true;
    try{
      var r=await postDash('api/executor/import',{kind:$('#execImportKind').value,url:url,profile:EX.active});
      var j=await r.json();
      if(!r.ok||!j.ok) throw new Error(j.error||('HTTP '+r.status));
      if(j.view){
        EX.view=j.view; EX.version=j.view.version||''; EX.dirty=false;
        if(!execProfile(EX.active)) EX.active=j.view.default_profile;
        renderExecutor();
      }
      $('#execImportURL').value='';
      execNotice('#execImportNotice','已导入 '+(j.imported&&j.imported.name?j.imported.name:'')+'（默认启用，已加入 '+EX.active+'）','');
      toast('导入成功','success');
    }catch(e){
      execNotice('#execImportNotice',(e&&e.message)?e.message:'导入失败','danger');
    }finally{btn.disabled=false}
  }
  if($('#execSave')) $('#execSave').addEventListener('click',saveExecutor);
  if($('#execCreate')) $('#execCreate').addEventListener('click',createExecutorProfile);
  if($('#execImportBtn')) $('#execImportBtn').addEventListener('click',importExecutorUnit);
  if($('#execImportURL')) $('#execImportURL').addEventListener('keydown',function(e){if(e.key==='Enter'){e.preventDefault();importExecutorUnit()}});
  if($('#execProfiles')) $('#execProfiles').addEventListener('click',function(e){
    var b=e.target.closest('[data-exec-profile]'); if(!b) return;
    EX.active=b.getAttribute('data-exec-profile'); renderExecutor();
  });
  document.addEventListener('change',function(e){
    var t=e.target;
    if(t.id==='execDefault'){
      if(!EX.view) return;
      EX.view.default_profile=t.value; EX.dirty=true;
      $('#execState').textContent='未保存'; return;
    }
    var sec=t.getAttribute&&t.getAttribute('data-exec-sec');
    if(!sec) return;
    var idx=parseInt(t.getAttribute('data-exec-idx'),10);
    var p=execProfile(EX.active); if(!p||!p[sec]||!p[sec][idx]) return;
    if(p[sec][idx].required){t.checked=true;return}
    p[sec][idx].enabled=!!t.checked;
    EX.dirty=true;
    $('#execState').textContent='未保存';
  });
  if($('#auditReload')) $('#auditReload').addEventListener('click',loadAudit);
  document.addEventListener('click',async function(e){
    if(!ME.is_admin) return;
    var role=e.target.closest('[data-role]');
    if(role){
      var r=await postDash('api/admin/users',{op:'role',user:role.getAttribute('data-role'),role:role.getAttribute('data-val')});
      var j=await r.json(); if(j.ok){toast('已更新角色','success');loadAdmin()}else toast(j.error||'失败','danger'); return;
    }
    var pd=e.target.closest('[data-passwd]');
    if(pd){
      var u=pd.getAttribute('data-passwd');
      var np=prompt('为 '+u+' 设置新密码：');
      if(np===null) return;
      var r2=await postDash('api/admin/users',{op:'passwd',user:u,pass:np});
      var j2=await r2.json(); if(j2.ok){toast('已改密','success')}else toast(j2.error||'失败','danger'); return;
    }
    var du=e.target.closest('[data-deluser]');
    if(du){
      var u2=du.getAttribute('data-deluser');
      if(!confirm('删除账号 '+u2+'？')) return;
      var r3=await postDash('api/admin/users',{op:'del',user:u2});
      var j3=await r3.json(); if(j3.ok){toast('已删除','success');loadAdmin()}else toast(j3.error||'失败','danger'); return;
    }
    if(e.target.closest('#userAdd')){
      var un=$('#newUser'), up=$('#newPass'), ur=$('#newRole');
      if(!un.value||!up.value){toast('请填用户名与密码','danger');return}
      var r4=await postDash('api/admin/users',{op:'add',user:un.value,pass:up.value,role:ur.value});
      var j4=await r4.json(); if(j4.ok){toast('已添加','success');loadAdmin()}else toast(j4.error||'失败','danger');
    }
  });

  /* ---------- 设置 ---------- */
  // 两份配置的磁盘版本（ETag）：每次保存都回送，服务端做乐观锁校验。
  var SETTINGS_BACKENDS=[], SETTINGS_VERSIONS={};
  function scSet(id,v){var el=document.getElementById(id);if(el)el.value=(v===null||v===undefined)?'':String(v)}
  function scChk(id,v){var el=document.getElementById(id);if(el)el.checked=!!v}
  function scNum(id,def){var el=document.getElementById(id);var n=parseFloat(el?el.value:'');return isFinite(n)?n:def}
  function scInt(id,def){var n=scNum(id,def);return Math.round(n)}
  function scStr(id){var el=document.getElementById(id);return el?el.value:''}
  function scObj(id,label){
    var el=document.getElementById(id);var v=JSON.parse((el&&el.value)||'{}');
    if(!v||typeof v!=='object'||Array.isArray(v)) throw new Error(label+' 必须是 JSON 对象');
    return v;
  }
  function schedPayload(){
    return {mode:scStr('scMode'),
      local:{cgroup:scStr('scLocalCgroup'),mem_reserve_mb:scInt('scLocalMemReserve',0),safety_mb:scInt('scLocalSafetyMB',0),
        max_local_cli:scInt('scLocalMaxCLI',0),max_local_adapters:scInt('scLocalMaxAdapters',0),
        pressure_full_limit:scNum('scLocalPressure',0),resume_cost_mb:scInt('scLocalResumeCost',0),
        resume_safety_mb:scInt('scLocalResumeSafety',0),overflow_no_executor:!!(document.getElementById('scLocalOverflow')||{}).checked,
        pin_overflow_max:!!(document.getElementById('scLocalPinOverflow')||{}).checked,
        agent_cost_mb:scObj('scLocalAgentCost','agent_cost_mb'),adapter_cost_mb:scObj('scLocalAdapterCost','adapter_cost_mb')},
      remote:{mem_reserve_mb:scInt('scRemoteMemReserve',0),safety:scNum('scRemoteSafety',0),
        max_load_per_cpu:scNum('scRemoteMaxLoad',0),queue_wait_s:scInt('scRemoteQueueWait',0),
        est_mb:scObj('scRemoteEst','est_mb')},
      affinity:{enabled:!!(document.getElementById('scAffEnabled')||{}).checked,ttl_hours:scInt('scAffTTL',0),
        max_entries:scInt('scAffMaxEntries',0),wait_s:scInt('scAffWait',0),strict:!!(document.getElementById('scAffStrict')||{}).checked},
      colab:{enabled:!!(document.getElementById('scLeasedEnabled')||{}).checked,
        require_lease:!!(document.getElementById('scLeasedRequireLease')||{}).checked,
        drain_before_s:scInt('scLeasedDrain',0),min_remaining_s:scInt('scLeasedMinRemaining',0),
        reserve_slots:scInt('scLeasedReserveSlots',0),max_load_per_cpu:scNum('scLeasedMaxLoad',0),
        max_mem_used_pct:scNum('scLeasedMaxMem',0),failure_threshold:scInt('scLeasedFailThreshold',0),
        failure_cooldown_s:scInt('scLeasedCoolS',0),rotation_lead_s:scInt('scLeasedRotationLead',0),
        affinity_scope:scStr('scLeasedAffinityScope'),prefer_stable:!!(document.getElementById('scLeasedPreferStable')||{}).checked},
      reap:{enabled:!!(document.getElementById('scReapEnabled')||{}).checked,dry_run:!!(document.getElementById('scReapDryRun')||{}).checked,
        min_age_s:scInt('scReapMinAge',0),keep_newest:scInt('scReapKeepNewest',0),scope:scStr('scReapScope'),
        sigkill:!!(document.getElementById('scReapSigkill')||{}).checked,max_kills:scInt('scReapMaxKills',0),
        grace_s:scInt('scReapGrace',0),disconnect_zombies:!!(document.getElementById('scReapZombie')||{}).checked,
        zombie_min_age_s:scInt('scReapZombieAge',0),disconnect_queued:!!(document.getElementById('scReapQueued')||{}).checked,
        queued_timeout_s:scInt('scReapQueuedTimeout',0),remote_queued_timeout_s:scInt('scReapRemoteQueuedTimeout',0)},
      agents:scObj('scAgents','agents')};
  }
  function saveErr(jj){
    if(jj&&jj.conflict) return '保存冲突：配置已被其他实例或页面修改，请刷新后重试（'+(jj.error||'')+'）';
    return (jj&&jj.error)||'保存失败';
  }
  // 派发方案：#rtExecList 的行顺序即 order；勾选的后端才进 order，
  // 未勾选的后端不参与派发。local 的复选框就是 include_local：balance 下
  // 勾选=本地参与均衡，priority 下勾选=本地进入优先顺序；不再另设开关。
  function rtScheme(){
    var r=document.querySelector('input[name="rtScheme"]:checked');
    return r?r.value:'priority';
  }
  function rtMetricVal(){
    var r=document.querySelector('input[name="rtMetric"]:checked');
    return r?r.value:'score';
  }
  function rtExecHint(n){
    if(n==='local') return '本机后端';
    if(n==='agent') return '常驻执行端';
    if(n==='colab') return '临时执行端';
    return '后端';
  }
  function renderExecList(names, checkedSet){
    var box=$('#rtExecList'); if(!box) return;
    box.innerHTML=names.map(function(n){
      var on=checkedSet.indexOf(n)>=0;
      return '<div class="rt-exec-row" data-be="'+esc(n)+'" style="display:flex;align-items:center;gap:8px;padding:3px 0">'
        +'<label class="chk" style="margin:0"><input type="checkbox" data-exec-chk'+(on?' checked':'')+'> <b>'+esc(n)+'</b></label>'
        +'<span style="flex:1;opacity:.75;font-size:12px">'+esc(rtExecHint(n))+(n==='local'?'（勾选=均衡时包含本地）':'')+'</span>'
        +'<button class="btn mini-btn" type="button" data-move="-1" title="上移">↑</button>'
        +'<button class="btn mini-btn" type="button" data-move="1" title="下移">↓</button>'
        +'</div>';
    }).join('');
  }
  function syncSchemeUI(){
    var scheme=rtScheme();
    var mb=$('#rtMetricBox'); if(mb) mb.style.display=(scheme==='balance')?'':'none';
    var nt=$('#rtNotice'); if(nt) nt.textContent=(scheme==='balance')
      ?'负载均衡：勾选的远端后端按均衡口径分流；本地后端只在勾选时参与均衡，否则只做兜底。未勾选的后端不参与派发；至少保留一个可用执行器。亲和后端离线默认排队等它重连，勾选后立即换下一个在线后端；运行中掉线不切换（换后端会丢上下文）。'
      :'执行器优先：按上表勾选顺序依次尝试，满了或不可用再溢出到下一个；未勾选的后端不参与派发；至少保留一个可用执行器。order 为空时按 backends.json 的 priority 排序（全部参与）。亲和后端离线默认排队等它重连，勾选后立即换下一个在线后端；运行中掉线不切换（换后端会丢上下文）。';
  }
  async function loadSettings(){
    if(!ME.is_admin) return;
    try{
      var r=await fetch('api/settings',{cache:'no-store'});
      var j=await r.json();
      SETTINGS_VERSIONS=j.versions||{};
      var rt=j.routing||{};
      var mode=rt.mode||'priority';
      var sr=document.querySelector('input[name="rtScheme"][value="'+mode+'"]'); if(sr) sr.checked=true;
      var mr=document.querySelector('input[name="rtMetric"][value="'+(rt.balance_metric||'score')+'"]'); if(mr) mr.checked=true;
      // 执行器列表：backends.json 的名字 + order 里多余的名字（不丢弃）。
      var beNames=(j.backends||[]).map(function(b){return b.name});
      var order=(rt.order||[]).filter(function(x){return x});
      order.forEach(function(n){ if(beNames.indexOf(n)<0) beNames.push(n); });
      // 勾选集：order 非空即为候选集；balance 下本地由 include_local 决定
      // （order 里有 local 但 include_local 关着时，本地实际不参与均衡）；
      // priority 下 order 为空表示全部参与。
      var checked=[];
      if(mode==='balance'){
        checked=order.length?order.filter(function(n){return n!=='local'}):beNames.filter(function(n){return n!=='local'});
        if(rt.include_local) checked.push('local');
      }else{
        checked=order.length?order.slice():beNames.slice();
      }
      // 显示顺序：勾选的按 order 顺序（其余按 backends 顺序），未勾选的排后面。
      var seq=checked.slice();
      beNames.forEach(function(n){ if(seq.indexOf(n)<0) seq.push(n); });
      renderExecList(seq, checked);
      syncSchemeUI();
      var fo=$('#rtFailover'); if(fo) fo.checked=!!rt.failover_on_drop;
      var aw=$('#rtAffinityWait'); if(aw) aw.value=rt.affinity_wait_s||0;
      var saveBtn=$('#rtSave'); if(saveBtn) saveBtn.hidden=!ME.is_admin;
      var sub=$('#settingssub'); if(sub) sub.textContent=(mode==='balance'?'负载均衡':'执行器优先')+' · '+((rt.order||[]).join(' → ')||'默认顺序');
      SETTINGS_BACKENDS=j.backends||[];
      var ml=$('#rtMaxLoad'); if(ml) ml.value=(j.max_load_per_cpu||1);
      var hint=$('#rtMaxLoadHint'); if(hint) hint.textContent='当前生效 '+((j.gates||[])[0]||{}).value+' （CPU×阈值）';
      // 三道负载门逐条展示：值来自磁盘，不再拿本实例内存里的旧值冒充。
      var gb=$('#stGates');
      if(gb) gb.innerHTML=(j.gates||[]).map(function(g){
        return '<div class="gate-row"><span class="mono">'+esc(g.source)+'</span><b>'+esc(g.value)+'</b><span>'+esc(g.effect)+'</span></div>';
      }).join('')||'<div class="tl-muted">暂无负载门数据</div>';
      // 调度策略表单：全部字段从磁盘回显；文本型 JSON 对象是唯一需要手工编辑的字段。
      var sd=j.sched||{}, sl=sd.local||{}, sr=sd.remote||{}, sa=sd.affinity||{}, sc=sd.colab||{}, sp=sd.reap||{};
      scSet('scMode',sd.mode||'observe');
      scSet('scRemoteMaxLoad',sr.max_load_per_cpu); scSet('scRemoteMemReserve',sr.mem_reserve_mb);
      scSet('scRemoteSafety',sr.safety); scSet('scRemoteQueueWait',sr.queue_wait_s);
      scSet('scRemoteEst',JSON.stringify(sr.est_mb||{},null,2));
      scSet('scLeasedMaxLoad',sc.max_load_per_cpu); scChk('scLeasedEnabled',!!sc.enabled);
      scChk('scLeasedRequireLease',!!sc.require_lease); scSet('scLeasedDrain',sc.drain_before_s);
      scSet('scLeasedMinRemaining',sc.min_remaining_s); scSet('scLeasedReserveSlots',sc.reserve_slots);
      scSet('scLeasedMaxMem',sc.max_mem_used_pct); scSet('scLeasedFailThreshold',sc.failure_threshold);
      scSet('scLeasedCoolS',sc.failure_cooldown_s); scSet('scLeasedRotationLead',sc.rotation_lead_s);
      scSet('scLeasedAffinityScope',sc.affinity_scope||'lease'); scChk('scLeasedPreferStable',!!sc.prefer_stable);
      scSet('scLocalCgroup',sl.cgroup||''); scSet('scLocalMemReserve',sl.mem_reserve_mb);
      scSet('scLocalSafetyMB',sl.safety_mb); scSet('scLocalMaxCLI',sl.max_local_cli);
      scSet('scLocalMaxAdapters',sl.max_local_adapters); scSet('scLocalPressure',sl.pressure_full_limit);
      scSet('scLocalResumeCost',sl.resume_cost_mb); scSet('scLocalResumeSafety',sl.resume_safety_mb);
      scChk('scLocalOverflow',!!sl.overflow_no_executor); scChk('scLocalPinOverflow',!!sl.pin_overflow_max);
      scSet('scLocalAgentCost',JSON.stringify(sl.agent_cost_mb||{},null,2));
      scSet('scLocalAdapterCost',JSON.stringify(sl.adapter_cost_mb||{},null,2));
      scChk('scAffEnabled',!!sa.enabled); scSet('scAffTTL',sa.ttl_hours);
      scSet('scAffMaxEntries',sa.max_entries); scSet('scAffWait',sa.wait_s); scChk('scAffStrict',!!sa.strict);
      scChk('scReapEnabled',!!sp.enabled); scChk('scReapDryRun',!!sp.dry_run);
      scSet('scReapMinAge',sp.min_age_s); scSet('scReapKeepNewest',sp.keep_newest);
      scSet('scReapScope',sp.scope||'wrapper'); scChk('scReapSigkill',!!sp.sigkill);
      scSet('scReapMaxKills',sp.max_kills); scSet('scReapGrace',sp.grace_s);
      scChk('scReapZombie',!!sp.disconnect_zombies); scSet('scReapZombieAge',sp.zombie_min_age_s);
      scChk('scReapQueued',!!sp.disconnect_queued); scSet('scReapQueuedTimeout',sp.queued_timeout_s);
      scSet('scReapRemoteQueuedTimeout',sp.remote_queued_timeout_s);
      scSet('scAgents',JSON.stringify(sd.agents||{},null,2));
      var rh=$('#scRemoteHint'); if(rh) rh.textContent='当前生效 '+((j.gates||[])[1]||{}).value+'：sched manager 的远端准入，preflight 不认这里。';
      var ch=$('#scLeasedHint'); if(ch) ch.textContent='当前生效 '+((j.gates||[])[2]||{}).value+'：仅临时执行端策略段的准入，与 backends.json 的负载门无关。';
      var tb=$('#stBackends');
      if(tb){
        tb.innerHTML=(j.backends||[]).map(function(b){
          return '<tr><td>'+esc(b.name)+'</td><td>'+esc(b.local?'本地':(b.url||''))+'</td><td>'+b.priority+'</td><td>'+b.max_concurrent+'</td><td data-ok="'+esc(b.name)+'">…</td><td>'+(b.has_token?'有':'无')+'</td></tr>';
        }).join('')||'<tr><td colspan="6">（无后端）</td></tr>';
      }
      var paths=$('#stPaths');
      if(paths) paths.textContent='backends: '+((j.paths&&j.paths.backends)||'—')+' · sched: '+((j.paths&&j.paths.sched)||'—');
      var pre=$('#stSched');
      if(pre) pre.textContent=JSON.stringify({sched:j.sched,routing:j.routing,gates:j.gates,versions:j.versions},null,2);
      // 在线状态来自 /api/state 的实时快照（settings 本身不做健康探测）。
      try{
        var rs=await fetch('api/state',{cache:'no-store'});
        var st2=await rs.json();
        var okByName={};
        (st2.backends||[]).forEach(function(b){okByName[b.name]=!!b.ok});
        document.querySelectorAll('#stBackends [data-ok]').forEach(function(td){
          var n=td.getAttribute('data-ok');
          td.textContent=(n in okByName)?(okByName[n]?'在线':'离线'):'—';
        });
      }catch(e2){}
      decorateTables(document);
    }catch(e){}
  }
  document.addEventListener('click',async function(e){
    if(e.target.closest('#rtMaxLoadSave')){
      if(!ME.is_admin) return;
      var v=parseFloat(($('#rtMaxLoad')&&$('#rtMaxLoad').value)||'');
      if(isNaN(v)||v<=0){toast('max_load_per_cpu 必须 > 0','danger');return}
      try{
        var rr=await postDash('api/settings',{op:'save_backends',backends:SETTINGS_BACKENDS,max_load_per_cpu:v,expected:SETTINGS_VERSIONS});
        var jj=await rr.json();
        if(jj.ok){SETTINGS_BACKENDS=jj.backends||[];SETTINGS_VERSIONS=jj.versions||{};toast('preflight 负载门已保存（新会话立即生效）','success');loadSettings()}
        else toast(saveErr(jj),'danger');
      }catch(err){toast('请求失败','danger')}
      return;
    }
    if(e.target.closest('#schedSave')){
      if(!ME.is_admin) return;
      var payload;
      try{ payload=schedPayload(); }
      catch(pe){ toast('调度 JSON 字段格式错误：'+(pe.message||pe),'danger'); return; }
      if(!(payload.remote.max_load_per_cpu>0)||!(payload.colab.max_load_per_cpu>0)){
        toast('remote 与临时执行端 max_load_per_cpu 必须 > 0','danger'); return;
      }
      try{
        var sr2=await postDash('api/settings',{op:'save_sched',sched:payload,expected:SETTINGS_VERSIONS});
        var sj=await sr2.json();
        if(sj.ok){SETTINGS_VERSIONS=sj.versions||{};toast('调度策略已保存并生效（其他 dash 实例 2s 内同步）','success');loadSettings()}
        else toast(saveErr(sj),'danger');
      }catch(err){toast('请求失败','danger')}
      return;
    }
    var mv=e.target.closest('[data-move]');
    if(mv){
      var row=mv.closest('.rt-exec-row');
      if(row){
        var dir=parseInt(mv.getAttribute('data-move'),10);
        var sib=dir<0?row.previousElementSibling:row.nextElementSibling;
        if(sib){ if(dir<0) row.parentNode.insertBefore(row,sib); else row.parentNode.insertBefore(sib,row); }
      }
      return;
    }
    if(!e.target.closest('#rtSave')) return;
    if(!ME.is_admin) return;
    var rows=Array.prototype.slice.call(document.querySelectorAll('#rtExecList .rt-exec-row'));
    var orderVal=rows.filter(function(r){ var c=r.querySelector('[data-exec-chk]'); return c&&c.checked; }).map(function(r){ return r.getAttribute('data-be'); });
    if(!orderVal.length){ toast('至少保留一个可用执行器','danger'); return; }
    var waitVal=parseInt(($('#rtAffinityWait')&&$('#rtAffinityWait').value)||'0',10);
    if(isNaN(waitVal)||waitVal<0) waitVal=0;
    var body={op:'save_routing',routing:{mode:rtScheme(),order:orderVal,balance_metric:rtMetricVal(),include_local:orderVal.indexOf('local')>=0,failover_on_drop:!!($('#rtFailover')&&$('#rtFailover').checked),affinity_wait_s:waitVal},expected:SETTINGS_VERSIONS};
    try{
      var r=await postDash('api/settings',body);
      var j=await r.json();
      if(j.ok){SETTINGS_VERSIONS=j.versions||{};toast('分流策略已保存（新会话立即生效）','success');loadSettings()}
      else toast(saveErr(j),'danger');
    }catch(err){toast('请求失败','danger')}
  });
  // 切换派发方案时即时显隐均衡口径区与说明（不保存，只改展示）。
  document.addEventListener('change',function(e){
    if(e.target&&e.target.name==='rtScheme') syncSchemeUI();
  });

  /* ---------- 刷新 / 设备识别 ---------- */
  $('#refresh').addEventListener('click',function(){tick()});
  $('#noticeRetry').addEventListener('click',function(){tick()});
  document.addEventListener('visibilitychange',function(){
    if(document.hidden) clearTimeout(timer);
    else tick();
  });

  var MOBILE_UA=/Android|iPhone|iPod|Mobile|HarmonyOS|Windows Phone/i;
  function detectDevice(){
    var touch=navigator.maxTouchPoints||0;
    var ua=navigator.userAgent||'';
    var mobile=MOBILE_UA.test(ua)||
      (matchMedia('(hover:none) and (pointer:coarse)').matches&&window.innerWidth<=1024)||
      (/Macintosh/i.test(ua)&&touch>1);
    root.dataset.device=mobile?'mobile':'desktop';
  }
  detectDevice();
  var resizeTimer=null;
  window.addEventListener('resize',function(){
    clearTimeout(resizeTimer);
    resizeTimer=setTimeout(function(){
      detectDevice();
      if(window.innerWidth>760) setNav(false,false);
      spy();
    },150);
  },{passive:true});

  /* ---------- Agents ---------- */
  // 面板不直接调 codeg API：读 /api/agents（manifest+状态），写操作追加进
  // agent-ops.jsonl，由 bridge agent reconcile 消费。写仅 admin。
  function agentRegLabel(r){
    if(r==='loaded') return '<span class="badge badge-xs badge-success"><span class="dot"></span>已加载</span>';
    if(r==='unloaded') return '<span class="badge badge-xs badge-outline">已停用（未加载）</span>';
    return '<span class="badge badge-xs badge-outline">未知（未上报）</span>';
  }
  function agentSmokeLabel(sm){
    if(!sm) return '<span class="tl-muted">—</span>';
    if(sm.ok) return '<span class="badge badge-xs badge-success">通过</span> <span class="tl-muted">'+esc(sm.tool_calls||0)+' tool</span>';
    return '<span class="badge badge-xs badge-danger" title="'+esc(sm.error||'')+'">失败</span>';
  }
  function agentResidentLabel(r){
    if(!r.has_manifest) return '<span class="tl-muted">—</span>';
    return r.resident? '<span class="badge badge-xs badge-info">常驻</span>' : '<span class="badge badge-xs badge-outline">按需</span>';
  }
  function agentInstallLabel(r){
    if(r.installed){
      var v=r.installed_version? (' '+esc(r.installed_version)):'';
      return '<span class="badge badge-xs badge-success">本机已装</span>'+v;
    }
    return '<span class="badge badge-xs badge-outline">未装</span>';
  }
  // 远端逐后端状态：可达的后端标 ok，不可达的各自标 503/超时/错误，
  // 一个后端失败不再被画成整张表失败。
  function agentRemoteLabel(list){
    if(!list||!list.length) return '<span class="tl-muted">—</span>';
    return list.map(function(s){
      var name=esc(s.backend||'?');
      var cls='badge-success', txt='ok';
      if(s.failure){
        cls=(s.failure==='timeout')?'badge-warning':'badge-danger';
        txt=(s.failure==='timeout')?'超时':(s.status_code?String(s.status_code):'错误');
      }else if(!s.exists){
        cls='badge-outline'; txt='缺';
      }
      var tip=s.error||s.adapter||'';
      return '<span class="badge badge-xs '+cls+'" title="'+esc(tip)+'">'+name+' '+txt+'</span>';
    }).join(' ');
  }
  function agentOps(r){
    if(!ME.is_admin) return '<span class="tl-muted">只读</span>';
    if(!r.has_driver) return '<span class="tl-muted">—</span>';
    var id=esc(r.registry_id);
    var btns=[];
    btns.push('<button class="btn small" data-agent-op="create" data-rid="'+id+'" type="button">创建</button>');
    btns.push('<button class="btn small" data-agent-op="load" data-rid="'+id+'" type="button">加载</button>');
    btns.push('<button class="btn small" data-agent-op="unload" data-rid="'+id+'" type="button">卸载</button>');
    btns.push('<button class="btn small" data-agent-op="purge" data-rid="'+id+'" type="button">清理</button>');
    var resLabel=r.resident?'取消常驻':'设常驻';
    btns.push('<button class="btn small" data-agent-op="resident" data-rid="'+id+'" data-resident="'+(r.resident?'false':'true')+'" type="button">'+resLabel+'</button>');
    return btns.join(' ');
  }
  function renderAgents(v){
    var box=$('#agentsRows'), sub=$('#agentssub'), paths=$('#agentsPaths'), ops=$('#agentsOps');
    if(!box) return;
    if(!v){ box.innerHTML='<tr><td colspan="10" class="tl-muted">加载中…</td></tr>'; return; }
    if(!v.enabled){
      sub&&(sub.textContent=''); box.innerHTML='<tr><td colspan="10" class="tl-muted">未启用（bridge dash -agents）</td></tr>';
      return;
    }
    var rows=v.rows||[];
    if(sub) sub.textContent=rows.length+' 个已知 agent'+(v.error?(' · '+v.error):'');
    if(paths&&v.paths) paths.textContent='manifest '+esc(v.paths.manifest||'—')+' · ops '+esc(v.paths.ops||'—')+' · status '+esc(v.paths.status||'—');
    if(!rows.length){
      box.innerHTML='<tr><td colspan="10" class="tl-muted">暂无 agent</td></tr>';
    }else{
      box.innerHTML=rows.map(function(r){
        var name='<div style="font-weight:600">'+esc(r.display_name||r.registry_id)+'</div><div class="tl-muted mono" style="font-size:11px">'+esc(r.registry_id)+'</div>';
        var last=r.last_used?fmtAge(Math.floor(Date.now()/1000)-r.last_used):'—';
        var auth=r.auth_kind?('<span class="badge badge-xs badge-outline" title="'+esc(r.auth_note||'')+'">'+esc(r.auth_kind)+'</span>'):'<span class="tl-muted">—</span>';
        return '<tr>'+
          '<td>'+name+'</td>'+
          '<td>'+agentResidentLabel(r)+'</td>'+
          '<td>'+agentRegLabel(r.registration)+'</td>'+
          '<td>'+agentInstallLabel(r)+'</td>'+
          '<td>'+agentRemoteLabel(r.remote)+'</td>'+
          '<td class="mono">'+esc(r.pin||'—')+'</td>'+
          '<td class="tl-muted">'+last+'</td>'+
          '<td>'+agentSmokeLabel(r.smoke)+'</td>'+
          '<td>'+auth+'</td>'+
          '<td>'+agentOps(r)+'</td>'+
        '</tr>';
      }).join('');
    }
    if(ops){
      var list=v.ops||[];
      if(!list.length){ ops.innerHTML='<div class="tl-muted">暂无操作</div>'; }
      else ops.innerHTML=list.map(function(o){
        var tone=o.status==='failed'?'bad':(o.status==='pending'?'warn':'');
        var st='<span class="badge badge-xs '+(o.status==='failed'?'badge-danger':(o.status==='done'?'badge-success':'badge-outline'))+'">'+esc(o.status||'pending')+'</span>';
        var bits=[st,'<span class="src-name">'+esc(o.kind)+' '+esc(o.registry_id)+'</span>',
          '<span class="tl-muted">'+esc(o.actor||'—')+' · '+fmtTime(o.ts)+'</span>'];
        if(o.error) bits.push('<span class="bad">'+esc(String(o.error).slice(0,120))+'</span>');
        return '<div class="src-row'+(tone?(' '+tone):'')+'">'+bits.join(' ')+'</div>';
      }).join('');
    }
  }
  async function loadAgents(){
    try{
      var r=await fetch('api/agents',{cache:'no-store'});
      var v=await r.json();
      if(!r.ok&&v&&v.ok===false){ renderAgents({enabled:false}); return; }
      renderAgents(v);
    }catch(e){
      var box=$('#agentsRows');
      if(box) box.innerHTML='<tr><td colspan="10" class="bad">加载失败：'+esc(e&&e.message?e.message:e)+'</td></tr>';
    }
  }
  async function queueAgentOp(kind,rid,args){
    var r=await postDash('api/agents',{kind:kind,registry_id:rid,args:args||{}});
    var v=await r.json();
    if(!r.ok||v.ok===false){ toast(v.error||('HTTP '+r.status),'danger'); return; }
    toast('已入队 '+kind+' '+rid+'（等待 reconcile）','success');
    renderAgents(v);
  }
  if($('#agentsReload')) $('#agentsReload').addEventListener('click',loadAgents);
  document.addEventListener('click',function(e){
    var btn=e.target.closest('[data-agent-op]');
    if(!btn) return;
    var kind=btn.getAttribute('data-agent-op'), rid=btn.getAttribute('data-rid');
    if(kind==='create'){
      if(!confirm('创建 '+rid+'？将走自动创建流水线（装 adapter + 配认证 + 注册 + 冒烟），认证不通会干净失败。')) return;
      queueAgentOp('create',rid,{});
    }else if(kind==='resident'){
      var want=btn.getAttribute('data-resident')==='true';
      queueAgentOp('resident',rid,{resident:want});
    }else if(kind==='purge'){
      if(!confirm('清理 '+rid+'？会在卸载基础上清理本地缓存/远端产物。')) return;
      queueAgentOp('purge',rid,{});
    }else{
      queueAgentOp(kind,rid,{});
    }
  });

  // —— 密钥库：只写值一次，读只读元数据 ——
  var CRED={loaded:false,last:null};
  function credNotice(text,kind){
    var el=$('#credNotice'); if(!el) return;
    el.className='notice'+(kind?(' '+kind):'');
    el.textContent=text||''; el.hidden=!text;
  }
  function credSplit(id){
    var el=$(id); if(!el||!el.value) return [];
    return el.value.split(/[,\s]+/).filter(function(s){return !!s});
  }
  function credsRowsHTML(list){
    if(!list||!list.length) return '<tr><td colspan="8" class="tl-muted">（尚无条目）</td></tr>';
    return list.map(function(e){
      var pol=[];
      if(e.policy){
        if(e.policy.ops&&e.policy.ops.length) pol.push('ops:'+e.policy.ops.join('/'));
        if(e.policy.repos&&e.policy.repos.length) pol.push('repos:'+e.policy.repos.join(','));
        if(e.policy.refs&&e.policy.refs.length) pol.push('refs:'+e.policy.refs.join(','));
        if(e.policy.hosts&&e.policy.hosts.length) pol.push('hosts:'+e.policy.hosts.join(','));
        if(e.policy.models&&e.policy.models.length) pol.push('models:'+e.policy.models.join(','));
      }
      var cls=e.status==='active'?'ok':'bad';
      var rot=e.needs_rotation?' <span class="bad">待轮换</span>':' ';
      return '<tr>'+
        '<td>'+esc(e.name)+'</td>'+
        '<td>'+esc(e.kind)+'</td>'+
        '<td>v'+esc(e.version)+'</td>'+
        '<td class="'+cls+'">'+esc(e.status)+'</td>'+
        '<td>'+esc(e.use_count||0)+'</td>'+
        '<td>'+esc(e.expires_at||'—')+rot+'</td>'+
        '<td class="tl-muted" style="max-width:280px;word-break:break-all">'+esc(pol.join(' · ')||'—')+'</td>'+
        '<td><button class="btn" type="button" data-cred-pick="'+esc(e.name)+'">选中</button> '+
            '<button class="btn" type="button" data-cred-del="'+esc(e.name)+'">删除</button></td>'+
      '</tr>';
    }).join('');
  }
  var manifestReturnHandled=false;
  function handleManifestReturn(){
    if(manifestReturnHandled) return;
    if(!(ME.creds_on&&ME.is_admin)) return;
    var q;
    try{q=new URLSearchParams(location.search)}catch(e){return}
    var mr=q.get('creds_manifest');
    if(!mr) return;
    manifestReturnHandled=true;
    var sec=$('#creds'); if(sec&&sec.scrollIntoView) sec.scrollIntoView({block:'start'});
    loadCreds();
    if(mr==='ok') credNotice('已写入 '+(q.get('name')||'git_app')+'（值未回显）','success');
    else credNotice(q.get('error')||'创建失败','danger');
    try{if(window.history&&history.replaceState) history.replaceState(null,'',location.pathname+location.hash)}catch(e){}
  }
  function renderCreds(v){
    var box=$('#credsRows'), sub=$('#credssub'), paths=$('#credsPaths');
    var mb=$('#credManifestBtn');
    if(mb) mb.hidden=!(v&&v.enabled!==false&&v.ok!==false&&v.manifest_window);
    if(!box) return;
    if(!v||v.enabled===false||v.ok===false){
      box.innerHTML='<tr><td colspan="8" class="tl-muted">'+(v&&v.error?esc(v.error):'未启用（-creds-broker-socket 或旧版 -creds-store/-creds-key-file）')+'</td></tr>';
      if(sub) sub.textContent='';
      return;
    }
    CRED.last=v; CRED.loaded=true;
    box.innerHTML=v.missing_store?'<tr><td colspan="8" class="tl-muted">密钥库尚未初始化</td></tr>':credsRowsHTML(v.entries);
    if(sub) sub.textContent=v.missing_store?'':(v.entries||[]).length+' 条';
    if(paths) paths.textContent=v.store?('库文件：'+v.store):'';
  }
  async function loadCreds(){
    try{
      var r=await fetch('api/creds',{cache:'no-store'});
      var v=await r.json();
      renderCreds(v);
    }catch(e){
      var box=$('#credsRows');
      if(box) box.innerHTML='<tr><td colspan="8" class="bad">加载失败：'+esc(e&&e.message?e.message:e)+'</td></tr>';
      var mb=$('#credManifestBtn'); if(mb) mb.hidden=true;
    }
  }
  function credBody(op){
    var kind=$('#credKind')?$('#credKind').value:'git';
    var mode=$('#credUpstreamMode')?$('#credUpstreamMode').value:'auto';
    var upstream=($('#credUpstream')&&$('#credUpstream').value.trim())||'';
    if(mode==='auto') upstream='';
    var b={
      op:op,
      name:($('#credName')&&$('#credName').value.trim())||'',
      kind:kind,
      username:($('#credUser')&&$('#credUser').value.trim())||'',
      upstream:upstream,
      expires_at:($('#credExpires')&&$('#credExpires').value.trim())||'',
      ops:credSplit('#credOps'),
      refs:credSplit('#credRefs'),
      models:credSplit('#credModels')
    };
    var scope=credSplit('#credScope');
    if(kind==='api') b.hosts=scope; else b.repos=scope;
    var rd=parseInt(($('#credRotateDays')&&$('#credRotateDays').value)||'0',10);
    b.rotate_after_days=isNaN(rd)?0:rd;
    if(op!=='delete') b.secret=($('#credSecret')&&$('#credSecret').value)||'';
    return b;
  }
  function credClearSecret(){
    var s=$('#credSecret'); if(s) s.value='';
    var f=$('#credFile'); if(f) f.value='';
  }
  async function credSubmit(op){
    if(!op) return;
    var body=credBody(op);
    if(!body.name){ credNotice('缺少名称','danger'); return; }
    if(!body.secret && (op==='import'||op==='update'||op==='rotate')){ credNotice('缺少凭据值','danger'); return; }
    if(op==='update'||op==='delete'||op==='rotate'){
      if(!confirm(op+' 条目 '+body.name+'？')) return;
    }
    try{
      var r=await postDash('api/creds',body);
      var v=await r.json();
      credClearSecret();
      if(!r.ok||v.ok===false){ credNotice((v&&v.error)||('HTTP '+r.status),'danger'); return; }
      credNotice((op==='delete'?'已删除 ':'已写入 ')+body.name+'（值未回显）','success');
      if(v.entries) renderCreds({ok:true,enabled:true,entries:v.entries,store:CRED.last&&CRED.last.store});
      else loadCreds();
    }catch(e){
      credClearSecret();
      credNotice('请求失败：'+(e&&e.message?e.message:e),'danger');
    }
  }
  async function manifestStart(){
    var btn=$('#credManifestBtn'); if(btn) btn.disabled=true;
    try{
      var r=await postDash('api/creds/manifest/start',{});
      var v=await r.json();
      if(!r.ok||!v.ok){ credNotice((v&&v.error)||('HTTP '+r.status),'danger'); if(btn) btn.disabled=false; return; }
      var f=document.createElement('form');
      f.method='POST'; f.action=v.action; f.style.display='none';
      var inp=document.createElement('input');
      inp.type='hidden'; inp.name='manifest'; inp.value=JSON.stringify(v.manifest||{});
      f.appendChild(inp); document.body.appendChild(f); f.submit();
    }catch(e){
      if(btn) btn.disabled=false;
      credNotice('请求失败：'+(e&&e.message?e.message:e),'danger');
    }
  }
  if($('#credManifestBtn')) $('#credManifestBtn').addEventListener('click',manifestStart);
  if($('#credsReload')) $('#credsReload').addEventListener('click',loadCreds);
  if($('#credImportBtn')) $('#credImportBtn').addEventListener('click',function(){credSubmit('import')});
  if($('#credUpdateBtn')) $('#credUpdateBtn').addEventListener('click',function(){credSubmit('update')});
  if($('#credRotateBtn')) $('#credRotateBtn').addEventListener('click',function(){credSubmit('rotate')});
  if($('#credClear')) $('#credClear').addEventListener('click',function(){credClearSecret();credNotice('','')});
  if($('#credPickFile')) $('#credPickFile').addEventListener('click',function(){var f=$('#credFile');if(f)f.click()});
  if($('#credFile')) $('#credFile').addEventListener('change',function(){
    var f=this.files&&this.files[0]; if(!f) return;
    var fr=new FileReader();
    fr.onload=function(){var s=$('#credSecret');if(s)s.value=String(fr.result||'').trim();credNotice('已从本地文件读入 '+f.name+'，确认后提交','success')};
    fr.readAsText(f);
  });
  document.addEventListener('click',function(e){
    var pick=e.target.closest('[data-cred-pick]');
    if(pick){
      var nm=pick.getAttribute('data-cred-pick');
      var n=$('#credName'); if(n) n.value=nm;
      credNotice('已选中 '+nm+'（填入新值后可轮换）','success');
      return;
    }
    var del=e.target.closest('[data-cred-del]');
    if(del){
      var name=del.getAttribute('data-cred-del');
      if(!confirm('删除条目 '+name+'？删除后使用该条目的能力立即失效。')) return;
      postDash('api/creds',{op:'delete',name:name}).then(function(r){return r.json()}).then(function(v){
        if(v&&v.ok){ credNotice('已删除 '+name,'success'); if(v.entries) renderCreds({ok:true,enabled:true,entries:v.entries,store:CRED.last&&CRED.last.store}); else loadCreds(); }
        else credNotice((v&&v.error)||'删除失败','danger');
      }).catch(function(err){ credNotice('请求失败：'+(err&&err.message?err.message:err),'danger'); });
    }
  });

  spy();
  tick();
})();
</script>
</body>
</html>
`
