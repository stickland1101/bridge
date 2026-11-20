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

/* ---------- 后端卡片 ---------- */
.grid{display:grid;grid-template-columns:1fr;gap:16px;align-items:start}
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
:root[data-device=mobile] .kill{width:36px;height:36px}
:root[data-device=mobile] .nav-link{min-height:44px}
:root[data-device=mobile] .menu button{min-height:40px}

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
.log-view .lv-warn{color:var(--warning)}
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

/* —— 会话生命周期 / 失败事件 —— */
.sess-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(330px,1fr));gap:14px;align-items:start}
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
.fail-toolbar{display:flex;flex-wrap:wrap;align-items:center;gap:10px;margin-bottom:12px}
.fail-toolbar label{color:var(--muted);font-size:12px;display:inline-flex;align-items:center;gap:6px}
.filter-chip{padding:3px 10px;border:1px solid var(--control-border);border-radius:999px;font-size:11px;color:var(--muted);cursor:pointer}
.filter-chip.is-active{background:var(--accent-soft);border-color:var(--accent);color:var(--accent);font-weight:600}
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
      <a class="nav-link" data-sec="logs" href="#logs" id="navLogs" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 5h16M4 10h16M4 15h11M4 20h8"/></svg>
        <span>日志</span>
      </a>
      <a class="nav-link" data-sec="admin" href="#admin" id="navAdmin" hidden>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3 4 6v6c0 5 3.4 8.3 8 9 4.6-.7 8-4 8-9V6l-8-3z"/><path d="m9 12 2 2 4-4"/></svg>
        <span>管理</span>
      </a>
    </nav>
    <div class="side-foot">
      <div class="side-health">
        <span class="dot" id="sideDot"></span>
        <span id="sideText">正在连接…</span>
      </div>
      <div class="side-meta">
        <span id="ver">bridge</span>
        <span>5s 刷新</span>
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
        </section>
      </section>
      <section class="view" id="backends">
        <div class="section-bar">
          <span id="bksub">正在加载后端…</span>
          <span>按优先级排序</span>
        </div>
        <div class="grid" id="grid">
          <div class="empty-state">
            <span class="spinner" aria-hidden="true"></span>
            <strong>正在加载</strong>
            <p>连接面板采集数据…</p>
          </div>
        </div>
      </section>
      <section class="view" id="queue"><div id="qbox"></div></section>
      <section class="view" id="sessions" hidden>
        <div class="section-bar"><h2>会话生命周期</h2><span id="sesssub"></span></div>
        <div class="fail-toolbar" style="margin-top:12px">
          <label>状态</label>
          <button class="filter-chip is-active" data-sess-filter="all" type="button">全部</button>
          <button class="filter-chip" data-sess-filter="failed" type="button">失败</button>
          <button class="filter-chip" data-sess-filter="fallback" type="button">回落本地</button>
          <button class="filter-chip" data-sess-filter="running" type="button">运行中</button>
          <label>数量 <select id="sessN" class="input"><option value="50">50</option><option value="100" selected>100</option><option value="200">200</option></select></label>
          <button class="btn small" id="sessReload" type="button">刷新</button>
        </div>
        <div class="sess-grid" id="sessGrid"><div class="empty-state"><span class="spinner"></span><strong>加载会话…</strong></div></div>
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
  var tone=function(p){return p>=90?'bad':p>=75?'warn':''};
  var badge=function(text,t,name){
    return '<span class="badge badge-xs '+(t||'badge-outline')+'">'+(name?'<span class="dot"></span>':'')+esc(text)+'</span>';
  };

  var root=document.documentElement;
  var shell=$('#shell'), content=$('#content'), grid=$('#grid'), qbox=$('#qbox');
  var pageTitle=$('#pageTitle'), health=$('#health'), refreshAt=$('#refreshAt');
  var sub=$('#sub'), avail=$('#avail'), segbar=$('#segbar');
  var sideDot=$('#sideDot'), sideText=$('#sideText'), ver=$('#ver'), foot=$('#foot');
  var notice=$('#notice'), noticeText=$('#noticeText'), toastEl=$('#toast');
  var modal=$('#modal'), mBody=$('#mBody'), mOk=$('#mOk'), mCancel=$('#mCancel'), mClose=$('#mClose');
  var burger=$('#burger'), scrim=$('#scrim'), sidebar=$('#sidebar');
  var sections=Array.prototype.slice.call(document.querySelectorAll('section.view'));
  var names={overview:'概览',backends:'后端',queue:'串行闸门',sessions:'会话',failures:'失败事件',logs:'日志',admin:'管理'};
  var ME={user:'',role:'',is_admin:false,admin_on:false,logs_on:false,sessions_on:false};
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

  function card(b){
    var s=b.sys||{};
    var live=!!(b.ok&&s&&s.ok);
    var agents=(b.procs||[]).filter(function(p){return p.agent}).length;
    var head='<header class="card-head"><div class="card-id">'+
      '<div class="card-name"><h2>'+esc(b.name)+'</h2>'+
      badge(b.ok?'在线':'离线',b.ok?'badge-success':'badge-danger',true)+
      '<span class="tag">'+(b.local?'本机':'远端')+'</span></div>'+
      '<div class="card-endpoint mono" title="'+esc(b.url||'')+'">'+esc(b.url||(b.local?'local':''))+'</div></div>'+
      '<div class="card-side"><span>'+(b.ok?(Math.round(Number(b.latency_ms)||0)+' ms'):'—')+'</span>'+
      (live&&s.uptime_s?'<span>运行 '+dur(s.uptime_s)+'</span>':'')+'</div></header>';
    var body='<div class="card-body">';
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
    body+='</div>';
    var inner=systemFacts(b)+procTable(b);
    if(live&&inner){
      body+='<details class="more" data-k="more-'+(b.name||'')+'"'+(agents?' data-open="1" open':'')+'>'+
        '<summary>系统画像与进程'+IC.chevD+'</summary><div class="more-body">'+inner+'</div></details>';
    }
    return '<article class="card" data-b="'+esc(b.name)+'">'+head+body+'</article>';
  }

  function emptyBackends(){
    return '<div class="empty-state">'+IC.server+'<strong>还没有后端</strong><p>在 <code>~/.config/bridge/backends.json</code> 里添加后端后，这里会自动出现。</p></div>';
  }

  function qrow(t,label,x){
    return '<li class="qrow">'+badge(label,'badge-'+t,true)+
      '<span class="when mono">'+(x.elapsed_s?dur(x.elapsed_s):'—')+'</span>'+
      '<span class="cmd" title="'+esc(x.cmd)+'">'+esc(x.cmd)+'</span>'+
      '<span class="pid">#'+esc(x.pid)+'</span></li>';
  }

  function queuePanel(q){
    if(!q||!q.path) return '';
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

  function emptyQueue(){return ''}

  function render(st){
    var bs=(st&&st.backends)||[];
    var live=bs.filter(function(b){return b.ok&&b.sys&&b.sys.ok});
    var okN=bs.filter(function(b){return b.ok}).length;
    var bad=bs.filter(function(b){return !b.ok});
    var badNames=bad.map(function(b){return b.name});
    var maxJobs=0,act=0,maxSess=0,sess=0;
    bs.forEach(function(b){
      maxJobs+=Number(b.max_jobs)||0;
      act+=Number(b.active)||0;
      maxSess+=Number(b.max_sessions)||0;
      sess+=Number(b.sessions)||0;
    });
    var jobPct=maxJobs?act/maxJobs*100:0;
    var sessPct=maxSess?sess/maxSess*100:0;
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

    avail.innerHTML='<strong>'+okN+'</strong><span>/ '+bs.length+'</span>';
    segbar.innerHTML=bs.length?bs.map(function(b){
      return '<i class="'+(b.ok?'ok':'bad')+'" style="flex:1"></i>';
    }).join(''):'<i class="none" style="flex:1"></i>';

    var caption='采集于 '+fmtTime(st&&st.ts)+' · 5s 自动刷新';
    if(!bs.length) caption='还没有配置后端 · 5s 自动刷新';
    if(badNames.length) caption='<span class="bad">'+esc(badNames.join('、'))+' 离线</span> · '+caption;
    sub.innerHTML=caption;

    setFact('Jobs',maxJobs?(act+' / '+maxJobs):'—',maxJobs?('占用 '+Math.round(jobPct)+'%'):'未设置上限',maxJobs?tone(jobPct):'');
    setFact('Sess',maxSess?(sess+' / '+maxSess):'—',maxSess?('占用 '+Math.round(sessPct)+'%'):'未设置上限',maxSess?tone(sessPct):'');
    setFact('Mem',live.length?(Math.round(memAvg)+'%'):'—',
      live.length?(memWorstName?'峰值 '+memWorstName+' '+Math.round(memWorst)+'%':'峰值 —'):'等待画像',
      live.length?tone(memWorst):'');
    setFact('Load',live.length?loadAvg.toFixed(2):'—',
      live.length?((cores||'?')+' 核 · '+live.length+' 台画像'):'等待画像',
      live.length?tone(loadPct):'');

    health.className='badge '+(bs.length?(bad.length?'badge-danger':'badge-success'):'badge-outline');
    health.innerHTML='<span class="dot"></span>'+(bs.length?(okN+'/'+bs.length+' 在线'):'未配置');
    sideDot.className='dot '+(bs.length?(bad.length?'bad':'ok'):'');
    sideText.textContent=bs.length?(okN+' / '+bs.length+' 在线'):'尚未配置后端';
    refreshAt.textContent=fmtTime(st&&st.ts);
    ver.textContent=(st&&st.version)||'bridge';

    patch(grid,bs.length?bs.map(card).join(''):emptyBackends());
    bs.forEach(function(b){
      if(!(b.ok&&b.sys&&b.sys.ok)) return;
      var el=grid.querySelector('[data-b="'+String(b.name).replace(/"/g,'\\"')+'"]');
      if(!el) return;
      var chart=el.querySelector('[data-spark]');
      if(chart) chart.innerHTML=spark(b,Number(b.sys.cpu)||1);
    });

    var qhtml=queuePanel(st&&st.queue);
    patch(qbox,qhtml);
    var hasQueue=!!qhtml;
    $('#queue').style.display=hasQueue?'':'none';
    var qnav=document.querySelector('.nav-link[data-sec="queue"]');
    if(qnav) qnav.style.display=hasQueue?'':'none';

    $('#bksub').innerHTML=bs.length?esc(bs.length+' 个后端')+(bad.length?'<span class="bad"> · '+bad.length+' 个异常</span>':''):'还没有后端';
    var footParts=['<span>bridge dash · '+esc((st&&st.version)||'dev')+'</span>',
      '<span>采集于 '+fmtTime(st&&st.ts)+' · '+(root.dataset.device==='mobile'?'移动端视图':'桌面视图')+'</span>'];
    if(st&&st.history_err) footParts.push('<span class="bad">趋势落盘失败：'+esc(st.history_err)+'</span>');
    foot.innerHTML=footParts.join('');
    document.title=bad.length?('⚠ '+badNames.join('、')+' 离线 · bridge'):'bridge · 后端面板';
    applyMe(st&&st.me);
    if(!sectionsReady){sectionsReady=true;refreshSections()}
    spy();
  }

  // applyMe 根据后端下发的身份控制写操作与管理入口的可见性。
  function applyMe(me){
    ME=me||ME;
    var showLogs=!!ME.logs_on;
    var showAdmin=!!(ME.admin_on&&ME.is_admin);
    var showSess=!!ME.sessions_on;
    var nl=$('#navLogs'), na=$('#navAdmin'), ns=$('#navSessions'), nf=$('#navFailures');
    if(nl) nl.hidden=!showLogs;
    if(na) na.hidden=!showAdmin;
    if(ns) ns.hidden=!showSess;
    if(nf) nf.hidden=!showSess;
    var secLogs=$('#logs'), secAdmin=$('#admin'), secSess=$('#sessions'), secFail=$('#failures');
    if(secLogs) secLogs.hidden=!showLogs;
    if(secAdmin) secAdmin.hidden=!showAdmin;
    if(secSess) secSess.hidden=!showSess;
    if(secFail) secFail.hidden=!showSess;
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

  var timer=null,fails=0,inflight=false,spyTick=false;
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
      var r=await fetch('api/state',{cache:'no-store'});
      if(!r.ok) throw new Error('HTTP '+r.status);
      var st=await r.json();
      fails=0;
      notice.hidden=true;
      render(st);
      // 日志/管理页按需加载（首轮拉一次来源清单）。
      if(ME.logs_on&&!logSources.length) loadLogSources();
      var activeSec=(document.querySelector('section.view:not([hidden])')||{}).id;
      if(activeSec==='logs') loadLog();
      else if(activeSec==='sessions') loadSessions();
      else if(activeSec==='failures') loadFailures();
      else if(activeSec==='admin'){loadAdmin();loadAudit()}
      schedule(5000);
    }catch(e){
      fails++;
      if(fails>1){
        notice.hidden=false;
        noticeText.textContent='拉取面板数据失败：'+(e&&e.message?e.message:'网络错误')+'（已重试 '+fails+' 次）';
        foot.innerHTML='<span>bridge dash</span><span class="bad">拉取失败 · 5s 后重试</span>';
      }
      schedule(fails===1?1200:5000);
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
  function spy(){
    spyTick=false;
    var shown=sections.filter(function(s){return s.offsetParent!==null});
    if(!shown.length) return;
    var y=content.scrollTop+72, cur=shown[0];
    shown.forEach(function(s){
      if(s.offsetTop-content.offsetTop<=y) cur=s;
    });
    if(content.scrollTop+content.clientHeight>=content.scrollHeight-4) cur=shown[shown.length-1];
    var id=cur.id;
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
  var stateLabel={success:'成功',failed:'失败',fallback:'回落本地',running:'运行中'};
  var kindTone={START:'info',ROUTE:'info',CONNECT:'info',RESUME:'ok',RETRY:'warn',DISCONNECT:'err',FALLBACK:'err',END:'ok'};
  var sessCache=[], failCache=[];

  function sessCard(s){
    var tone=s.state==='success'?'ok':s.state==='failed'?'err':s.state==='fallback'?'warn':'info';
    var when=s.end?fmtTime(s.end):fmtTime(s.start);
    var head='<div class="sess-card-head"><span class="sid">#'+esc(sessionlogShort(s.id))+'</span>'+
      '<span class="state-pill state-'+esc(s.state)+'"><span class="dot '+tone+'"></span>'+esc(stateLabel[s.state]||s.state)+'</span></div>';
    var tl=(s.events||[]).map(function(e){
      var t=kindTone[e.kind]||(e.fail?'err':'info');
      var detail=e.backend?esc(e.backend):'';
      if(e.code) detail+=(detail?' · ':'')+'code '+esc(e.code);
      if(e.reason) detail+=(detail?' · ':'')+esc(e.reason);
      return '<li class="tl-item"><span class="tl-dot '+t+'"></span><span class="tl-body">'+
        '<span class="tl-kind">'+esc(sessionlogKindLabel(e.kind))+'</span>'+
        '<span class="tl-when">'+fmtTime(e.ts)+(e.ms!=null?' (+'+dur(e.ms/1000)+')':'')+'</span>'+
        (detail?'<span class="tl-reason">'+detail+'</span>':'')+'</span></li>';
    }).join('');
    var foot='<div class="sess-foot">'+
      (s.backend?'<span>后端 <b>'+esc(s.backend)+'</b></span>':'')+
      (s.cwd?'<span>'+esc(s.cwd)+'</span>':'')+
      (s.retries?'<span>重试 '+esc(s.retries)+' 次</span>':'')+
      '<span>开始 '+fmtTime(s.start)+'</span></div>';
    return '<article class="card sess-card">'+head+'<div class="sess-card-body">'+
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
      $('#sesssub').textContent=sessCache.length+' 个会话'+(j&&j.err?' · '+esc(j.err):'');
      renderSessions();
    }catch(e){box.innerHTML='<div class="empty-state"><strong>加载失败</strong><p>'+esc(e&&e.message?e.message:'网络错误')+'</p></div>'}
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
    return ({START:'启动',ROUTE:'分流',CONNECT:'连接',RESUME:'恢复',RETRY:'重试',DISCONNECT:'断连',FALLBACK:'回落本地',END:'结束'})[k]||k;
  }
  function sessionlogShort(id){return id?String(id).slice(0,12):'—'}

  bindSessionEvents();

  function bindSessionEvents(){
    if($('#sessReload')) $('#sessReload').addEventListener('click',loadSessions);
    if($('#failReload')) $('#failReload').addEventListener('click',loadFailures);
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
      sel.innerHTML=logSources.map(function(s){
        return '<option value="'+esc(s.name)+'">'+esc(s.name)+(s.status==='missing'?' (缺失)':'')+'</option>';
      }).join('')||'<option value="">（无日志源）</option>';
      if(prev) sel.value=prev;
      $('#logsub').textContent=logSources.length+' 个来源';
      renderLogSourcesAdmin();
    }catch(e){}
  }
  function renderLogSourcesAdmin(){
    var box=$('#logSourcesAdmin');
    if(!box||!ME.is_admin) return;
    box.innerHTML='<div class="section-bar"><span>管理日志源</span></div>'+
      logSources.map(function(s){
        return '<div class="src-row"><span class="src-name">'+esc(s.name)+'</span>'+
          '<span class="src-path" title="'+esc(s.path)+'">'+esc(s.path)+'</span>'+
          '<span class="badge badge-xs '+(s.status==='ok'?'badge-success':'badge-danger')+'">'+
          (s.status==='ok'?'正常':'缺失')+'</span>'+
          '<button class="btn danger mini-btn" data-delsrc="'+esc(s.name)+'" type="button">删除</button></div>';
      }).join('')+
      '<div class="src-add">'+
        '<input class="input" id="srcName" placeholder="名称" />'+
        '<input class="input" id="srcPath" placeholder="/绝对路径/文件.log" />'+
        '<button class="btn primary mini-btn" id="srcAdd" type="button">添加</button>'+
      '</div>';
  }
  async function loadLog(){
    var sel=$('#logSource'), view=$('#logView');
    if(!sel||!view) return;
    var src=sel.value;
    if(!src){view.textContent='（无可用日志源）';return}
    var lines=$('#logLines')?$('#logLines').value:'200';
    try{
      var r=await fetch('api/logs?source='+encodeURIComponent(src)+'&lines='+lines,{cache:'no-store'});
      var j=await r.json();
      if(j&&j.ok){view.innerHTML=colorLog((j.lines||[]).join('\n'))||'（空文件）'}
      else{view.textContent='加载失败：'+((j&&j.error)||'HTTP '+r.status)}
    }catch(e){view.textContent='请求失败：'+(e&&e.message?e.message:'网络错误')}
  }
  function logAuto(on){
    clearTimeout(logTimer);
    if(on) logTimer=setTimeout(function(){loadLog();logAuto(true)},5000);
  }
  if($('#logReload')){
    $('#logReload').addEventListener('click',loadLog);
    $('#logSource').addEventListener('change',loadLog);
    $('#logAuto').addEventListener('change',function(e){logAuto(e.target.checked)});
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

  spy();
  tick();
})();
</script>
</body>
</html>
`
