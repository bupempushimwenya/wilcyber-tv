package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Android has no /etc/resolv.conf, so Go's own resolver would fail. The app passes the
// phone's DNS servers in TVP_DNS; public DNS is the last resort. Does nothing on a PC.
func init() {
	if runtime.GOOS != "android" && os.Getenv("TVP_DNS") == "" {
		return
	}
	var servers []string
	for _, s := range strings.Split(os.Getenv("TVP_DNS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			servers = append(servers, net.JoinHostPort(s, "53"))
		}
	}
	servers = append(servers, "8.8.8.8:53", "1.1.1.1:53")
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			d.Timeout = 4 * time.Second
			var last error
			for _, s := range servers {
				c, err := d.DialContext(ctx, network, s)
				if err == nil {
					return c, nil
				}
				last = err
			}
			return nil, last
		},
	}
}

func main() {
	configPath := flag.String("config", envOr("TVPLAYER_CONFIG", "config.json"), "settings file")
	statePath := flag.String("state", "", "resume positions and subtitle choices (default: next to the config)")
	listen := flag.String("listen", "", "override the listen address, for example 0.0.0.0:8032")
	flag.Parse()

	if *statePath == "" {
		*statePath = filepath.Join(filepath.Dir(*configPath), "state.json")
	}
	if err := os.MkdirAll(filepath.Dir(*configPath), 0o750); err != nil {
		log.Fatal(err)
	}
	stateDir := filepath.Dir(*statePath)
	if err := os.MkdirAll(stateDir, 0o750); err != nil {
		log.Fatal(err)
	}
	uploadDir, err := filepath.Abs(filepath.Join(stateDir, "uploads"))
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(uploadDir, 0o750); err != nil {
		log.Fatal(err)
	}

	store, err := NewConfigStore(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	state, err := LoadStateStore(*statePath)
	if err != nil {
		log.Fatal(err)
	}

	a := newApp(store, state, uploadDir)
	a.rebuild()
	go a.fetchMissingSubtitles()

	addr := store.Get().Listen
	if *listen != "" {
		addr = *listen
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           dvdWrap(a, a.routes()),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go a.runRescanLoop(ctx)
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Printf("TV Player running at http://%s", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	if err := state.Save(); err != nil {
		log.Printf("could not save state: %v", err)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// ---------- DVD converter: library videos to DVD-compliant .mpg ----------

type dvdJob struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Out      string `json:"out"`
	State    string `json:"state"` // queued, converting, done, error
	Pct      float64 `json:"pct"`
	Speed    string `json:"speed"`
	Error    string `json:"error,omitempty"`
	Size     int64  `json:"size"`
	Standard string `json:"standard"`
	Quality  string `json:"quality"`

	src    string
	cancel context.CancelFunc
	seq    int
}

type dvdManager struct {
	mu   sync.Mutex
	jobs map[string]*dvdJob
	sem  chan struct{}
	seq  int
}

var dvdMgr = &dvdManager{jobs: map[string]*dvdJob{}, sem: make(chan struct{}, 1)}

var reDvdDuration = regexp.MustCompile(`Duration:\s*(\d+):(\d+):([\d.]+)`)

// dvdWrap serves the DVD section and passes every other request to the normal routes.
func dvdWrap(a *app, next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dvd", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(dvdPage))
	})
	mux.HandleFunc("GET /api/dvd/jobs", a.handleDvdList)
	mux.HandleFunc("POST /api/dvd/convert", a.handleDvdStart)
	mux.HandleFunc("DELETE /api/dvd/jobs/{key}", a.handleDvdCancel)
	mux.Handle("/", next)
	return mux
}

func (a *app) handleDvdList(w http.ResponseWriter, r *http.Request) {
	m := dvdMgr
	m.mu.Lock()
	list := make([]dvdJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		list = append(list, *j)
	}
	m.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].seq < list[j].seq })
	writeJSON(w, http.StatusOK, map[string]any{"jobs": list, "ffmpeg": hasSlash(findBin("ffmpeg"))})
}

func (a *app) handleDvdStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs      []string `json:"ids"`
		OutDir   string   `json:"outDir"`
		Standard string   `json:"standard"`
		Quality  string   `json:"quality"`
		Paths    []string `json:"paths"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.IDs) == 0 && len(req.Paths) == 0 {
		writeError(w, http.StatusBadRequest, "Pick at least one video.")
		return
	}
	if !hasSlash(findBin("ffmpeg")) {
		writeError(w, http.StatusInternalServerError, "ffmpeg is not installed on the server.")
		return
	}
	dir := filepath.Clean(strings.TrimSpace(req.OutDir))
	if strings.TrimSpace(req.OutDir) == "" {
		writeError(w, http.StatusBadRequest, "Choose where to save the converted files.")
		return
	}
	if err := validateDirs("Output folder", []string{dir}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := dirWritable(dir); err != nil {
		writeError(w, http.StatusInternalServerError, friendlyWriteErr(err))
		return
	}
	std := "ntsc"
	if req.Standard == "pal" {
		std = "pal"
	}
	q := req.Quality
	if q != "small" && q != "high" {
		q = "standard"
	}
	type dvdItem struct{ label, src string }
	var items []dvdItem
	if len(req.IDs) > 0 {
		snap := a.current()
		if snap == nil {
			writeError(w, http.StatusServiceUnavailable, "The library is still loading.")
			return
		}
		for _, id := range req.IDs {
			v := snap.videoByID[id]
			if v == nil {
				continue
			}
			lbl := v.Title
			if v.Kind == "episode" {
				lbl = v.Group + " " + v.Title
			}
			items = append(items, dvdItem{lbl, v.Path})
		}
	}
	for _, p := range req.Paths {
		p = filepath.Clean(strings.TrimSpace(p))
		fi, err := os.Stat(p)
		if !filepath.IsAbs(p) || err != nil || !fi.Mode().IsRegular() || !videoExt[strings.ToLower(filepath.Ext(p))] {
			continue
		}
		items = append(items, dvdItem{strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), p})
	}
	m := dvdMgr
	queued := 0
	for _, it := range items {
		label := it.label
		m.mu.Lock()
		base := fileSafe(label)
		out := filepath.Join(dir, base+".mpg")
		for n := 2; ; n++ {
			taken := fileExists(out) || fileExists(out+".part")
			for _, o := range m.jobs {
				if o.Out == out && o.State != "error" {
					taken = true
				}
			}
			if !taken {
				break
			}
			out = filepath.Join(dir, fmt.Sprintf("%s (%d).mpg", base, n))
		}
		m.seq++
		ctx, cancel := context.WithCancel(context.Background())
		j := &dvdJob{Key: strconv.Itoa(m.seq), Title: label, Out: out, State: "queued",
			Standard: std, Quality: q, src: it.src, cancel: cancel, seq: m.seq}
		m.jobs[j.Key] = j
		m.mu.Unlock()
		go a.dvdRun(ctx, j)
		queued++
	}
	if queued == 0 {
		writeError(w, http.StatusNotFound, "Those videos could not be found.")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": queued})
}

func (a *app) handleDvdCancel(w http.ResponseWriter, r *http.Request) {
	m := dvdMgr
	m.mu.Lock()
	j := m.jobs[r.PathValue("key")]
	if j != nil {
		delete(m.jobs, j.Key)
	}
	m.mu.Unlock()
	if j != nil && j.cancel != nil {
		j.cancel()
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// dvdArgs builds an ffmpeg command that makes a standard DVD-Video MPEG-2 program stream:
// 720x480 (NTSC) or 720x576 (PAL), AC3 48 kHz stereo, closed GOPs, video under 8 Mbit/s,
// and the original picture shape kept with black bars instead of stretching.
func dvdArgs(src, out, std, quality string) []string {
	w, h, vw, vh := 720, 480, 854, 480
	fr, gop, sar := "30000/1001", "15", "32/27"
	if std == "pal" {
		h, vw, vh = 576, 1024, 576
		fr, gop, sar = "25", "12", "64/45"
	}
	vb := "5200k"
	switch quality {
	case "small":
		vb = "3800k"
	case "high":
		vb = "7200k"
	}
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=lanczos,"+
		"pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,scale=%d:%d:flags=lanczos,setsar=%s,fps=%s,format=yuv420p",
		vw, vh, vw, vh, w, h, sar, fr)
	return []string{"-hide_banner", "-nostats", "-loglevel", "info", "-progress", "pipe:1", "-y",
		"-i", src, "-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn",
		"-vf", vf,
		"-c:v", "mpeg2video", "-b:v", vb, "-maxrate", "8000k", "-bufsize", "1835008",
		"-g", gop, "-bf", "2", "-mbd", "rd", "-trellis", "1", "-cmp", "2", "-subcmp", "2",
		"-aspect", "16:9",
		"-c:a", "ac3", "-b:a", "224k", "-ar", "48000", "-ac", "2",
		"-f", "dvd", out}
}

func (a *app) dvdRun(ctx context.Context, j *dvdJob) {
	m := dvdMgr
	set := func(fn func(*dvdJob)) {
		m.mu.Lock()
		if m.jobs[j.Key] == j {
			fn(j)
		}
		m.mu.Unlock()
	}
	fail := func(msg string) {
		if ctx.Err() != nil {
			return
		}
		log.Printf("dvd convert %s: %s", j.Title, msg)
		set(func(j *dvdJob) { j.State, j.Error, j.Speed = "error", msg, "" })
	}
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}
	set(func(j *dvdJob) { j.State = "converting" })

	if err := os.MkdirAll(filepath.Dir(j.Out), 0o755); err != nil {
		fail(friendlyWriteErr(err))
		return
	}
	part := j.Out + ".part"
	cmd := exec.CommandContext(ctx, findBin("ffmpeg"), dvdArgs(j.src, part, j.Standard, j.Quality)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail(err.Error())
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		fail(err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		fail(err.Error())
		return
	}

	var dmu sync.Mutex
	dur := 0.0
	lastErr := ""
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			dmu.Lock()
			if dur == 0 {
				if mm := reDvdDuration.FindStringSubmatch(line); mm != nil {
					hh, _ := strconv.ParseFloat(mm[1], 64)
					mi, _ := strconv.ParseFloat(mm[2], 64)
					ss, _ := strconv.ParseFloat(mm[3], 64)
					dur = hh*3600 + mi*60 + ss
				}
			}
			lastErr = line
			dmu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
			if !ok {
				continue
			}
			switch k {
			case "out_time_us":
				us, err := strconv.ParseFloat(v, 64)
				dmu.Lock()
				d := dur
				dmu.Unlock()
				if err == nil && d > 0 {
					p := us / 1e6 / d * 100
					if p > 99.9 {
						p = 99.9
					}
					if p < 0 {
						p = 0
					}
					set(func(j *dvdJob) { j.Pct = p })
				}
			case "speed":
				set(func(j *dvdJob) { j.Speed = v })
			}
		}
	}()
	wg.Wait()
	werr := cmd.Wait()

	if ctx.Err() != nil {
		_ = os.Remove(part)
		return
	}
	if werr != nil {
		_ = os.Remove(part)
		dmu.Lock()
		msg := lastErr
		dmu.Unlock()
		if msg == "" {
			msg = werr.Error()
		}
		fail("ffmpeg failed: " + msg)
		return
	}
	if err := os.Rename(part, j.Out); err != nil {
		_ = os.Remove(part)
		fail(friendlyWriteErr(err))
		return
	}
	size := int64(0)
	if fi, err := os.Stat(j.Out); err == nil {
		size = fi.Size()
	}
	set(func(j *dvdJob) { j.State, j.Pct, j.Speed, j.Size = "done", 100, "", size })
	log.Printf("dvd convert saved: %s", j.Out)
}

const dvdPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#111418">
<title>DVD Converter</title>
<link rel="stylesheet" href="/settings.css">
<style>
.vrow{display:flex;align-items:center;gap:10px;padding:9px 2px;border-bottom:1px solid #2e2e2e;cursor:pointer;word-break:break-word}
.vrow input{flex:none;width:18px;height:18px}
.vlist{max-height:340px;overflow-y:auto;margin:8px 0}
.job{padding:10px 0;border-bottom:1px solid #2e2e2e}
.job .t{display:flex;justify-content:space-between;gap:10px}
.job .s{color:#9aa0a6;font-size:.85rem;margin-top:3px;word-break:break-all}
.job .s.bad{color:#ff8a80}
.pg{height:6px;border-radius:3px;background:#2a2e35;margin-top:6px;overflow:hidden}
.pg i{display:block;height:100%;width:0;background:#00a4dc;transition:width .4s}
.row2{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
.row2 select{padding:10px 12px;background:#0d0f12;color:#e8eaed;border:1px solid #3c4149;border-radius:8px;font:inherit}
#fq,#outDir{flex:1;min-width:0;padding:10px 12px;background:#0d0f12;color:#e8eaed;border:1px solid #3c4149;border-radius:8px;font:inherit}
</style>
</head>
<body>
<header class="top"><a href="/" class="back">&larr; Library</a><h1>DVD Converter</h1></header>
<main>
  <section class="panel">
    <h2>1. Pick videos</h2>
    <p class="hint">Videos from your library are converted to DVD-ready .mpg files that play in any DVD player.</p>
    <div class="row2"><input id="fq" type="search" placeholder="Search videos"><button type="button" class="btn small" id="selAll">Select shown</button><button type="button" class="btn small" id="selNone">Clear</button></div>
    <div id="vlist" class="vlist"></div>
    <div id="count" class="hint"></div>
  </section>
  <section class="panel">
    <h2>Or pick from any folder</h2>
    <p class="hint">Browse any folder on the server (including a USB drive) and tick any video files.</p>
    <div class="row2"><input id="srcPath" type="text" placeholder="/full/path/to/folder" autocapitalize="off" autocomplete="off" spellcheck="false" style="flex:1;min-width:0;padding:10px 12px;background:#0d0f12;color:#e8eaed;border:1px solid #3c4149;border-radius:8px;font:inherit"><button type="button" class="btn small" id="srcGo">Open</button><button type="button" class="btn small" id="srcAll">Select all here</button></div>
    <div id="srcList" class="vlist"></div>
    <div id="srcCount" class="hint"></div>
  </section>
  <section class="panel">
    <h2>2. Save to</h2>
    <p class="hint">Any folder on the server, including a USB drive (for example /media/you/USB).</p>
    <div class="row2"><input id="outDir" type="text" placeholder="/full/path/to/folder" autocapitalize="off" autocomplete="off" spellcheck="false"><button type="button" class="btn small" id="browse">Browse</button></div>
  </section>
  <section class="panel">
    <h2>3. Options</h2>
    <div class="row2">
      <select id="std"><option value="ntsc">NTSC (720x480, 29.97 fps)</option><option value="pal">PAL (720x576, 25 fps)</option></select>
      <select id="qual"><option value="small">Smaller files</option><option value="standard" selected>Balanced</option><option value="high">Best quality</option></select>
    </div>
    <p class="hint" style="margin-top:10px">Balanced is about 2 hours per 4.7 GB disc. The picture keeps its shape with black bars, never stretched. Output is MPEG-2 with Dolby Digital audio, the standard every DVD player accepts.</p>
    <button type="button" id="go" class="btn primary">Convert</button>
    <span id="status" role="status" style="margin-left:10px"></span>
  </section>
  <section class="panel">
    <h2>Conversions</h2>
    <div id="jobs"><p class="hint">Nothing yet.</p></div>
  </section>
</main>

<div id="picker" class="modal" hidden role="dialog" aria-modal="true">
  <div class="sheet">
    <header><h3>Choose a folder</h3><button type="button" id="pickClose" class="btn" aria-label="Close">&times;</button></header>
    <div class="pathbar"><input id="pathInput" type="text" placeholder="/full/path/to/folder" autocapitalize="off" autocomplete="off" spellcheck="false"><button type="button" id="pathGo" class="btn small">Go</button></div>
    <div class="crumb" id="crumb"></div>
    <p id="pickError" class="error" hidden></p>
    <ul id="pickList" class="dirs"></ul>
    <footer><button type="button" id="pickUse" class="btn primary">Use this folder</button></footer>
  </div>
</div>

<script>
(function(){
"use strict";
var $=function(s){return document.querySelector(s)};
function api(u,o){o=o||{};o.headers={"Content-Type":"application/json"};return fetch(u,o).then(function(r){return r.json().catch(function(){return {}}).then(function(d){if(!r.ok)throw new Error(d.error||("HTTP "+r.status));return d})})}
function setStatus(m,bad){var e=$("#status");e.textContent=m||"";e.className=bad?"bad":""}
function size(b){return b>=1073741824?(b/1073741824).toFixed(2)+" GB":Math.max(1,Math.round(b/1048576))+" MB"}
var vids=[],sel={},psel={},pickPath="",srcFiles=[];
function label(v){return v.kind==="episode"?v.group+" "+v.title:v.title}
function shown(){var w=$("#fq").value.toLowerCase().split(/\s+/).filter(Boolean);return vids.filter(function(v){var h=(label(v)+" "+v.name).toLowerCase();return w.every(function(x){return h.indexOf(x)>=0})})}
function renderVids(){
  var box=$("#vlist");box.textContent="";
  shown().slice(0,400).forEach(function(v){
    var r=document.createElement("label");r.className="vrow";
    var c=document.createElement("input");c.type="checkbox";c.checked=!!sel[v.id];
    c.addEventListener("change",function(){if(c.checked)sel[v.id]=1;else delete sel[v.id];count()});
    var s=document.createElement("span");s.textContent=label(v);
    r.appendChild(c);r.appendChild(s);box.appendChild(r);
  });
  count();
}
function count(){var n=Object.keys(sel).length+Object.keys(psel).length;$("#count").textContent=n?n+" selected":"";$("#srcCount").textContent=Object.keys(psel).length?Object.keys(psel).length+" file(s) picked from folders":""}

/* any-folder source browser */
function srcBrowse(path){
  api("/api/files/list?path="+encodeURIComponent(path||"")).then(function(d){
    $("#srcPath").value=d.path;srcFiles=[];
    var box=$("#srcList");box.textContent="";
    function folder(name,p){var r=document.createElement("div");r.className="vrow";r.textContent="\uD83D\uDCC1 "+name;r.addEventListener("click",function(){srcBrowse(p)});box.appendChild(r)}
    if(d.parent&&d.path!=="/")folder("..",d.parent);
    (d.entries||[]).forEach(function(e){
      if(e.dir){folder(e.name,e.path);return}
      if(e.kind!=="video")return;
      srcFiles.push(e);
      var r=document.createElement("label");r.className="vrow";
      var c=document.createElement("input");c.type="checkbox";c.checked=!!psel[e.path];
      c.addEventListener("change",function(){if(c.checked)psel[e.path]=1;else delete psel[e.path];count()});
      var s=document.createElement("span");s.textContent=e.name;
      r.appendChild(c);r.appendChild(s);box.appendChild(r);
    });
    count();
  }).catch(function(e){setStatus(e.message,true)});
}
$("#srcGo").onclick=function(){srcBrowse($("#srcPath").value.trim())};
$("#srcPath").addEventListener("keydown",function(e){if(e.key==="Enter"){e.preventDefault();srcBrowse($("#srcPath").value.trim())}});
$("#srcAll").onclick=function(){srcFiles.forEach(function(e){psel[e.path]=1});srcBrowse($("#srcPath").value.trim())};
srcBrowse("");
$("#fq").addEventListener("input",renderVids);
$("#selAll").onclick=function(){shown().forEach(function(v){sel[v.id]=1});renderVids()};
$("#selNone").onclick=function(){sel={};renderVids()};

api("/api/library").then(function(d){vids=d.videos||[];renderVids()}).catch(function(e){setStatus("Could not load the library: "+e.message,true)});

try{$("#outDir").value=localStorage.getItem("tvp:dvdOut")||"";$("#std").value=localStorage.getItem("tvp:dvdStd")||"ntsc";$("#qual").value=localStorage.getItem("tvp:dvdQ")||"standard"}catch(e){}

/* folder picker */
function parentOf(p){return p.replace(/\/[^\/]*\/?$/,"")||"/"}
function rows(list){var ul=$("#pickList");ul.textContent="";
  if(!list.length){var li=document.createElement("li");li.className="hint";li.style.padding="12px 4px";li.textContent="No sub-folders here.";ul.appendChild(li);return}
  list.forEach(function(d){var li=document.createElement("li");var b=document.createElement("button");b.type="button";b.className="row";b.textContent=d.name;b.addEventListener("click",function(){browse(d.path)});li.appendChild(b);ul.appendChild(li)});
}
function browse(path){
  var err=$("#pickError");err.hidden=true;
  api("/api/fs?path="+encodeURIComponent(path)).then(function(d){
    pickPath=d.path;$("#crumb").textContent=d.path;$("#pathInput").value=d.path;$("#pickUse").disabled=false;
    var up=d.path!=="/"?[{name:"..",path:d.parent||"/"}]:[];
    rows(up.concat(d.dirs||[]));
  }).catch(function(e){
    pickPath="";$("#pickUse").disabled=true;$("#pathInput").value=path||"";
    err.textContent=e.message;err.hidden=false;
    var l=[];if(path&&path!=="/")l.push({name:"..",path:parentOf(path)});l.push({name:"/ (top of the file system)",path:"/"});rows(l);
  });
}
$("#browse").onclick=function(){$("#picker").hidden=false;browse($("#outDir").value.trim()||"")};
$("#pickClose").onclick=function(){$("#picker").hidden=true};
$("#pathGo").onclick=function(){browse($("#pathInput").value.trim())};
$("#pathInput").addEventListener("keydown",function(e){if(e.key==="Enter"){e.preventDefault();browse($("#pathInput").value.trim())}});
$("#pickUse").onclick=function(){if(!pickPath)return;$("#outDir").value=pickPath;$("#picker").hidden=true};

/* start */
$("#go").onclick=function(){
  var ids=Object.keys(sel),paths=Object.keys(psel);
  if(!ids.length&&!paths.length){setStatus("Pick at least one video.",true);return}
  var out=$("#outDir").value.trim();
  if(!out){setStatus("Choose where to save.",true);return}
  try{localStorage.setItem("tvp:dvdOut",out);localStorage.setItem("tvp:dvdStd",$("#std").value);localStorage.setItem("tvp:dvdQ",$("#qual").value)}catch(e){}
  setStatus("Queuing...");
  api("/api/dvd/convert",{method:"POST",body:JSON.stringify({ids:ids,paths:paths,outDir:out,standard:$("#std").value,quality:$("#qual").value})})
   .then(function(d){setStatus("Queued "+d.queued+".");sel={};psel={};renderVids();srcBrowse($("#srcPath").value.trim());poll()})
   .catch(function(e){setStatus(e.message,true)});
};

/* jobs */
var timer=0;
function poll(){
  clearTimeout(timer);
  api("/api/dvd/jobs").then(function(d){
    renderJobs(d.jobs||[]);
    if(d.ffmpeg===false)setStatus("ffmpeg is not installed on the server.",true);
    var busy=(d.jobs||[]).some(function(j){return j.state==="queued"||j.state==="converting"});
    timer=setTimeout(poll,busy?1200:5000);
  }).catch(function(){timer=setTimeout(poll,5000)});
}
function renderJobs(list){
  var box=$("#jobs");box.textContent="";
  if(!list.length){var p=document.createElement("p");p.className="hint";p.textContent="Nothing yet.";box.appendChild(p);return}
  list.forEach(function(j){
    var r=document.createElement("div");r.className="job";
    var t=document.createElement("div");t.className="t";
    var n=document.createElement("b");n.textContent=j.title;
    var x=document.createElement("button");x.type="button";x.className="btn small";x.textContent=(j.state==="done"||j.state==="error")?"Dismiss":"Cancel";
    x.addEventListener("click",function(){api("/api/dvd/jobs/"+encodeURIComponent(j.key),{method:"DELETE"}).then(poll).catch(poll)});
    t.appendChild(n);t.appendChild(x);
    var s=document.createElement("div");s.className="s";
    var pg=document.createElement("div");pg.className="pg";var i=document.createElement("i");pg.appendChild(i);
    if(j.state==="queued"){s.textContent="Waiting..."}
    else if(j.state==="converting"){s.textContent=Math.floor(j.pct)+"%"+(j.speed?" · "+j.speed:"");i.style.width=j.pct+"%"}
    else if(j.state==="done"){s.textContent="Saved "+size(j.size)+" · "+j.out;i.style.width="100%"}
    else{s.className="s bad";s.textContent=j.error||"Failed.";pg.hidden=true}
    r.appendChild(t);r.appendChild(s);r.appendChild(pg);box.appendChild(r);
  });
}
poll();
})();
</script>
</body>
</html>
`
