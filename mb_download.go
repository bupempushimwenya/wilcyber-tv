package main

// MovieBox downloads for the TV Player.
//
// A download is saved inside your first video folder (…/MovieBox/…), so the normal
// library scan finds it. When it finishes the server also saves the matching subtitle
// next to the video, makes a thumbnail from the poster artwork, rescans the library,
// and falls back to the OpenSubtitles fetcher if MovieBox had no subtitle.

import (
	"crypto/sha1"
	"encoding/hex"
	"io/fs"
	"regexp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// mbReq is what the page sends to start a download.
type mbReq struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Title  string `json:"title"`
	Year   string `json:"year"`
	Series bool   `json:"series"`
	Se     int    `json:"se"`
	Ep     int    `json:"ep"`
	Res    int    `json:"res"`
	Cover  string `json:"cover"`
	Still  string `json:"still"`
	Bili   string `json:"bili,omitempty"` // Bilibili video id; set only for fallback downloads
	Goo    string `json:"goo,omitempty"`  // Goojara movie id; set only for fallback downloads
}

func (r mbReq) key() string { return fmt.Sprintf("%s-%d-%d", r.ID, r.Se, r.Ep) }

// mbJob is a download that is queued, running, waiting, paused or failed.
type mbJob struct {
	mbReq
	Key     string  `json:"key"`
	State   string  `json:"state"` // queued, downloading, waiting, paused, subtitles, error
	Done    int64   `json:"done"`
	Total   int64   `json:"total"`
	Speed   float64 `json:"speed"` // bytes per second
	Error   string  `json:"error,omitempty"`
	Quality int     `json:"quality"`
	Final   string  `json:"final,omitempty"`

	root   string
	paused bool
	cancel context.CancelFunc
	exited chan struct{} // closed when the running goroutine has fully stopped
}

// mbDone is a finished download, remembered across restarts.
type mbDone struct {
	mbReq
	Key  string `json:"key"`
	File string `json:"file"`
	Size int64  `json:"size"`
	Quality int `json:"quality"`
	Sub  bool   `json:"sub"`
	At   int64  `json:"at"`
}

type mbDoneOut struct {
	mbDone
	VideoID string `json:"videoId"`
}

type mbManager struct {
	mu   sync.Mutex
	path string
	jobs map[string]*mbJob
	done map[string]*mbDone
	sem  chan struct{}
}

func newMBManager(stateDir string) *mbManager {
	m := &mbManager{
		path: filepath.Join(stateDir, "mb_library.json"),
		jobs: map[string]*mbJob{},
		done: map[string]*mbDone{},
		sem:  make(chan struct{}, 3), // three downloads at a time, the rest wait in the queue
	}
	if b, err := os.ReadFile(m.path); err == nil {
		var list []*mbDone
		if json.Unmarshal(b, &list) == nil {
			for _, d := range list {
				m.done[d.Key] = d
			}
		}
	}
	return m
}

// saveLocked writes the finished list. The caller holds m.mu.
func (m *mbManager) saveLocked() {
	list := make([]*mbDone, 0, len(m.done))
	for _, d := range m.done {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].At > list[j].At })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmp := m.path + ".tmp"
	if os.WriteFile(tmp, b, 0o660) == nil {
		_ = os.Rename(tmp, m.path)
	}
}

func (m *mbManager) update(j *mbJob, fn func(*mbJob)) {
	m.mu.Lock()
	fn(j)
	m.mu.Unlock()
}

// decorate gives downloaded videos their real MovieBox titles in the library, so
// "Spider-Man: No Way Home" is not turned into "Spider Man No Way Home".
func (m *mbManager) decorate(snap *snapshot) {
	m.mu.Lock()
	byFile := make(map[string]*mbDone, len(m.done))
	for _, d := range m.done {
		byFile[d.File] = d
	}
	m.mu.Unlock()
	changed := false
	for _, v := range snap.Videos {
		d := byFile[v.Path]
		if d == nil {
			continue
		}
		if d.Series {
			v.Group = d.Title
		} else if y, err := strconv.Atoi(d.Year); err == nil && y > 1800 {
			v.Title = fmt.Sprintf("%s (%d)", d.Title, y)
		} else {
			v.Title = d.Title
		}
		changed = true
	}
	if changed {
		sort.Slice(snap.Videos, func(i, j int) bool { return videoLess(snap.Videos[i], snap.Videos[j]) })
	}
}


// inject makes sure every finished MovieBox download is in the snapshot, even if the
// folder scan missed it (changed folders, subtitle-folder overlap, slow storage).
func (m *mbManager) inject(snap *snapshot) {
	m.mu.Lock()
	files := make([]string, 0, len(m.done))
	for _, d := range m.done {
		files = append(files, d.File)
	}
	m.mu.Unlock()
	added := false
	for _, f := range files {
		id := makeID(f)
		if snap.videoByID[id] != nil {
			continue
		}
		fi, err := os.Stat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		v := newVideo(f, filepath.Dir(f), fi.Size())
		snap.Videos = append(snap.Videos, v)
		snap.videoByID[id] = v
		added = true
	}
	if added {
		sort.Slice(snap.Videos, func(i, j int) bool { return videoLess(snap.Videos[i], snap.Videos[j]) })
	}
}

// ---------- file names ----------

func fileSafe(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c < 32 || strings.ContainsRune(`\/:*?"<>|`, c) {
			b.WriteRune(' ')
		} else {
			b.WriteRune(c)
		}
	}
	out := strings.Trim(strings.Join(strings.Fields(b.String()), " "), ". ")
	if out == "" {
		out = "Untitled"
	}
	if r := []rune(out); len(r) > 110 {
		out = strings.TrimSpace(string(r[:110]))
	}
	return out
}

// mbDest is where a download goes. The names are chosen so the library reads them
// correctly: "Title (Year).mp4" for movies, "Series S01E02.mp4" for episodes.
func mbDest(root string, r mbReq, ext string) string {
	title := fileSafe(r.Title)
	if !r.Series {
		name := title
		if y, err := strconv.Atoi(r.Year); err == nil && y > 1800 {
			name = fmt.Sprintf("%s (%d)", title, y)
		}
		return filepath.Join(root, "MovieBox", "Movies", name, name+ext)
	}
	return filepath.Join(root, "MovieBox", "Series", title, fmt.Sprintf("Season %02d", r.Se),
		fmt.Sprintf("%s S%02dE%02d%s", title, r.Se, r.Ep, ext))
}

func mbExt(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		e := strings.ToLower(filepath.Ext(u.Path))
		if videoExt[e] {
			return e
		}
	}
	return ".mp4"
}

// ---------- HTTP handlers ----------

func (a *app) handleMBStart(w http.ResponseWriter, r *http.Request) {
	var req mbReq
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.ID == "" || req.Path == "" || req.Title == "" {
		writeError(w, http.StatusBadRequest, "The title, id and path are required.")
		return
	}
	if !req.Series {
		req.Se, req.Ep = 0, 0
	} else if req.Se < 1 || req.Ep < 1 {
		writeError(w, http.StatusBadRequest, "Pick a season and an episode first.")
		return
	}
	dirs := a.store.Get().VideoDirs
	if len(dirs) == 0 {
		// Fresh install (typical in the phone app): use the app's own storage, which is
		// always writable, and add it to the library folders automatically.
		def := filepath.Join(filepath.Dir(a.uploadDir), "videos")
		if err := os.MkdirAll(def, 0o750); err != nil {
			writeError(w, http.StatusInternalServerError, friendlyWriteErr(err))
			return
		}
		if _, err := a.store.Update(func(c *Config) { c.VideoDirs = []string{def} }); err != nil {
			writeError(w, http.StatusInternalServerError, "Could not save the default video folder: "+err.Error())
			return
		}
		dirs = []string{def}
	}
	if err := dirWritable(dirs[0]); err != nil {
		writeError(w, http.StatusInternalServerError, friendlyWriteErr(err))
		return
	}

	key := req.key()
	m := a.mb
	m.mu.Lock()
	if d := m.done[key]; d != nil && fileExists(d.File) {
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "state": "done"})
		return
	}
	if j := m.jobs[key]; j != nil && j.State != "error" {
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "state": j.State})
		return
	}
	job := &mbJob{mbReq: req, Key: key, State: "queued", root: dirs[0]}
	m.jobs[key] = job
	m.saveJobsLocked()
	m.mu.Unlock()

	a.mbLaunch(job)
	writeJSON(w, http.StatusAccepted, map[string]any{"key": key, "state": "queued"})
}

func (a *app) handleMBList(w http.ResponseWriter, r *http.Request) {
	m := a.mb
	m.mu.Lock()
	active := make([]*mbJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		c := *j
		active = append(active, &c)
	}
	done := make([]mbDoneOut, 0, len(m.done))
	pruned := false
	for k, d := range m.done {
		if !fileExists(d.File) {
			delete(m.done, k)
			pruned = true
			continue
		}
		done = append(done, mbDoneOut{mbDone: *d, VideoID: makeID(d.File)})
	}
	if pruned {
		m.saveLocked()
	}
	m.mu.Unlock()
	sort.Slice(active, func(i, j int) bool { return active[i].Key < active[j].Key })
	sort.Slice(done, func(i, j int) bool { return done[i].At > done[j].At })
	writeJSON(w, http.StatusOK, map[string]any{"active": active, "done": done})
}

func (a *app) handleMBCancel(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	m := a.mb
	m.mu.Lock()
	j := m.jobs[key]
	wasPaused := false
	if j != nil {
		wasPaused = j.paused
		delete(m.jobs, key)
		m.saveJobsLocked()
	}
	m.mu.Unlock()
	if j != nil {
		if j.cancel != nil {
			j.cancel()
		}
		// A paused job has nobody running to clean up, so remove its partial file here.
		if wasPaused && j.Final != "" {
			if j.exited != nil {
				select {
				case <-j.exited:
				case <-time.After(5 * time.Second):
				}
			}
			_ = os.Remove(j.Final + ".part")
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleMBDelete removes a finished download: the video, the subtitle and picture files saved
// next to it, its thumbnail and its entry in the saved list. The library is rescanned afterwards.
func (a *app) handleMBDelete(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	m := a.mb
	m.mu.Lock()
	d := m.done[key]
	file := ""
	if d != nil {
		file = d.File
	}
	m.mu.Unlock()
	if d == nil {
		writeError(w, http.StatusNotFound, "That download is not in the list.")
		return
	}
	if file != "" {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusInternalServerError, "Could not delete the file: "+err.Error())
			return
		}
		dir := filepath.Dir(file)
		stem := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)) + "."
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				n := e.Name()
				if e.IsDir() || !strings.HasPrefix(n, stem) {
					continue
				}
				ext := strings.ToLower(filepath.Ext(n))
				switch ext {
				case ".srt", ".vtt", ".ass", ".ssa", ".sub", ".jpg", ".jpeg", ".png":
				default:
					continue
				}
				// only "Name.srt" or "Name.en.srt" style files, never another title that shares the start of the name
				mid := strings.TrimSuffix(strings.ToLower(n[len(stem):]), ext)
				if mid == strings.TrimPrefix(ext, ".") {
					mid = ""
				}
				ok := len(mid) <= 14
				for _, c := range mid {
					if !(c >= 'a' && c <= 'z') && c != '.' {
						ok = false
					}
				}
				if ok {
					_ = os.Remove(filepath.Join(dir, n))
				}
			}
		}
		_ = os.Remove(a.thumbPath(makeID(file)))
		_ = os.Remove(mbMetaPath(file))
		isRoot := false
		for _, v := range a.store.Get().VideoDirs {
			if filepath.Clean(v) == dir {
				isRoot = true
			}
		}
		if !isRoot {
			_ = os.Remove(dir) // only succeeds when the title folder is now empty
		}
	}
	m.mu.Lock()
	delete(m.done, key)
	m.saveLocked()
	m.mu.Unlock()
	go a.rebuild()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleMBLocalVTT serves a library video's subtitle as WebVTT, so the MovieBox page can
// show it in its own player. The saved delay and speed fix are applied.
func (a *app) handleMBLocalVTT(w http.ResponseWriter, r *http.Request) {
	r.SetPathValue("id", r.URL.Query().Get("id"))
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	vs := a.state.Get(v.ID)
	sub, off := chosenSub(snap, v, vs)
	if sub == nil || off || (vs.SubPrefs != nil && !vs.SubPrefs.On) {
		http.Error(w, "No subtitle for this video.", http.StatusNotFound)
		return
	}
	cues, err := a.cuesFor(v, snap.subByID[sub.ID])
	if err != nil {
		http.Error(w, "This subtitle file could not be read.", http.StatusInternalServerError)
		return
	}
	offset, scale := 0.0, 1.0
	if vs.SubPrefs != nil {
		offset, scale = vs.SubPrefs.Offset, vs.SubPrefs.Scale
	}
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		s, e := c.S*scale+offset, c.E*scale+offset
		if e <= 0 {
			continue
		}
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", strings.Replace(srtTime(s), ",", ".", 1), strings.Replace(srtTime(e), ",", ".", 1), c.T)
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

// ---------- the download itself ----------

func (a *app) mbRun(ctx context.Context, job *mbJob) {
	m := a.mb
	fail := func(msg string) {
		if ctx.Err() != nil {
			return
		}
		log.Printf("moviebox download %s: %s", job.Title, msg)
		m.mu.Lock()
		job.State, job.Error, job.Speed = "error", msg, 0
		m.saveJobsLocked()
		m.mu.Unlock()
	}
	// Called when the context was stopped: pause keeps the partial file, cancel removes it.
	stopped := func() {
		m.mu.Lock()
		paused, f := job.paused, job.Final
		m.mu.Unlock()
		if !paused && f != "" {
			_ = os.Remove(f + ".part")
		}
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
	m.update(job, func(j *mbJob) {
		if !j.paused {
			j.State = "downloading"
		}
	})

	var final string
	var src *Sources
	failures, none := 0, 0
	fresh := false
	// wait shows the problem in the list and sleeps before the next try. It never gives up.
	wait := func(why error) bool {
		failures++
		fresh = true
		delay := time.Duration(failures) * 2 * time.Second
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		m.update(job, func(j *mbJob) {
			if !j.paused {
				j.State = "waiting"
			}
			j.Error = "Connection problem, retrying: " + why.Error()
			j.Speed = 0
		})
		return mbSleep(ctx, delay)
	}

	// Bilibili / Goojara fallback: download from that source, then skip MovieBox.
	if job.Bili != "" || job.Goo != "" {
		var f string
		var err error
		if job.Goo != "" {
			f, err = a.gooFetch(ctx, job)
		} else {
			f, err = a.biliFetch(ctx, job)
		}
		if ctx.Err() != nil {
			stopped()
			return
		}
		if err != nil {
			fail(err.Error())
			return
		}
		final = f
		goto finish
	}

	for {
		if ctx.Err() != nil {
			stopped()
			return
		}
		s, err := getSources(job.ID, job.Path, job.Se, job.Ep, fresh)
		if err != nil {
			if !wait(err) {
				stopped()
				return
			}
			continue
		}
		d, ok := matchQuality(s.Downloads, job.Res)
		if !ok {
			none++
			if none >= 5 {
				fail("Nothing is available to download for this account.")
				return
			}
			if !wait(errors.New("no download link yet")) {
				stopped()
				return
			}
			continue
		}
		none = 0
		src = s
		if final == "" {
			m.mu.Lock()
			final = job.Final
			m.mu.Unlock()
			if final == "" {
				final = mbDest(job.root, job.mbReq, mbExt(d.URL))
			}
			if err := os.MkdirAll(filepath.Dir(final), 0o750); err != nil {
				fail(friendlyWriteErr(err))
				return
			}
			m.mu.Lock()
			job.Final = final
			m.saveJobsLocked()
			m.mu.Unlock()
		}
		m.update(job, func(j *mbJob) {
			j.Quality = d.res()
			if !j.paused {
				j.State, j.Error = "downloading", ""
			}
		})
		if fi, err := os.Stat(final); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			break // already on disk
		}
		before := partSize(final + ".part")
		expired, err := a.mbFetch(ctx, job, d, final+".part")
		if ctx.Err() != nil {
			stopped()
			return
		}
		if partSize(final+".part") > before {
			failures = 0 // it moved forward, so start the retry delay over
		}
		if expired {
			if !wait(errors.New("the download link expired")) {
				stopped()
				return
			}
			continue
		}
		if err != nil {
			if !wait(err) {
				stopped()
				return
			}
			continue
		}
		if err := os.Rename(final+".part", final); err != nil {
			fail(friendlyWriteErr(err))
			return
		}
		break
	}
finish:
	if final == "" || !fileExists(final) {
		fail("The file could not be saved.")
		return
	}

	// Subtitles, artwork, then tell the library.
	m.update(job, func(j *mbJob) { j.State, j.Speed, j.Error = "subtitles", 0, "" })
	gotSub := a.mbSaveCaptions(ctx, src, final)
	if !gotSub && job.Bili != "" {
		gotSub = biliHasSubs(final)
	}
	if !gotSub && job.Goo != "" {
		gotSub = a.gooSaveSub(ctx, job, final)
	}
	a.mbSaveStill(makeID(final), job.Still)

	size := int64(0)
	if fi, err := os.Stat(final); err == nil {
		size = fi.Size()
	}
	m.mu.Lock()
	quality := job.Quality
	now := time.Now().Unix()
	for k, d := range m.done { // a copy found on disk after a reinstall is replaced by this full record
		if k != job.Key && d.File == final {
			delete(m.done, k)
		}
	}
	m.done[job.Key] = &mbDone{mbReq: job.mbReq, Key: job.Key, File: final, Size: size, Quality: quality, Sub: gotSub, At: now}
	writeMBMeta(final, mbMeta{mbReq: job.mbReq, Key: job.Key, Done: true, Quality: quality, Sub: gotSub, At: now})
	m.saveLocked()
	delete(m.jobs, job.Key)
	m.saveJobsLocked()
	m.mu.Unlock()

	snap := a.rebuild()
	if snap != nil {
		for _, v := range snap.Videos {
			if v.Path == final {
				a.fetchOneNow(v) // no-op when MovieBox's own subtitle matched; otherwise OpenSubtitles
				break
			}
		}
	}
	log.Printf("moviebox download saved: %s", final)
}

// partSize is how many bytes of a partial download are already on disk.
func partSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func mbSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// isDownloaded is true when path is a finished MovieBox download.
func (m *mbManager) isDownloaded(path string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.done {
		if d.File == path {
			return true
		}
	}
	return false
}

// handleMBLibrary lists finished MovieBox downloads joined with the main library, so the
// player can show a Downloads row: each item has its library id, resume position,
// thumbnail, stream link and subtitle link, and can be played straight away.
func (a *app) handleMBLibrary(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	m := a.mb
	m.mu.Lock()
	list := make([]mbDone, 0, len(m.done))
	for _, d := range m.done {
		if fileExists(d.File) {
			list = append(list, *d)
		}
	}
	m.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].At > list[j].At })

	type item struct {
		Key      string  `json:"key"`
		ID       string  `json:"id"`
		Title    string  `json:"title"`
		Year     string  `json:"year"`
		Series   bool    `json:"series"`
		Se       int     `json:"se"`
		Ep       int     `json:"ep"`
		Quality  int     `json:"quality"`
		Size     int64   `json:"size"`
		Sub      bool    `json:"sub"`
		At       int64   `json:"at"`
		Path     string  `json:"path"`
		VideoID  string  `json:"videoId"`
		InLib    bool    `json:"inLibrary"`
		Pos      float64 `json:"pos,omitempty"`
		Dur      float64 `json:"dur,omitempty"`
		Stream   string  `json:"stream,omitempty"`
		Thumb    string  `json:"thumb"`
		Cover    string  `json:"cover"`
		Folder   string  `json:"folder"`
	}
	out := make([]item, 0, len(list))
	for _, d := range list {
		id := makeID(d.File)
		it := item{Key: d.Key, ID: d.ID, Title: d.Title, Year: d.Year, Series: d.Series,
			Se: d.Se, Ep: d.Ep, Quality: d.Quality, Size: d.Size, Sub: d.Sub, At: d.At,
			Path: d.File, VideoID: id, Cover: d.Cover, Folder: filepath.Dir(d.File),
			Thumb: "/api/files/thumb?path=" + url.QueryEscape(d.File)}
		if snap != nil && snap.videoByID[id] != nil {
			it.InLib = true
			it.Stream = "/api/video/" + id + "/stream"
			if p := a.state.Get(id).Progress; p != nil {
				it.Pos, it.Dur = p.T, p.D
			}
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// mbFetch downloads d into part, resuming from whatever is already there.
// expired is true when the signed link was refused and fresh sources are needed.
func (a *app) mbFetch(ctx context.Context, job *mbJob, d Dl, part string) (expired bool, err error) {
	// If no data arrives for 30 seconds, drop the connection so the caller retries and resumes.
	ctx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	stall := time.AfterFunc(30*time.Second, cancelFetch)
	defer stall.Stop()

	var have int64
	if fi, e := os.Stat(part); e == nil {
		have = fi.Size()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", pageURL(job.Path, job.ID))
	req.Header.Set("Origin", siteOrigin)
	req.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := mediaClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 403, 410:
		return true, nil
	case 416:
		if cr := resp.Header.Get("Content-Range"); strings.HasPrefix(cr, "bytes */") {
			if n, e := strconv.ParseInt(strings.TrimPrefix(cr, "bytes */"), 10, 64); e == nil && n == have && have > 0 {
				return false, nil // it was already complete
			}
		}
		_ = os.Remove(part)
		return false, errors.New("restarting the download")
	case 200, 206:
	default:
		return false, fmt.Errorf("the server answered %d", resp.StatusCode)
	}

	flags := os.O_CREATE | os.O_WRONLY
	total := resp.ContentLength
	if resp.StatusCode == 206 {
		flags |= os.O_APPEND
		if cr := resp.Header.Get("Content-Range"); strings.Contains(cr, "/") {
			if n, e := strconv.ParseInt(cr[strings.LastIndex(cr, "/")+1:], 10, 64); e == nil {
				total = n
			}
		} else if total >= 0 {
			total += have
		}
	} else {
		flags |= os.O_TRUNC
		have = 0
	}
	f, err := os.OpenFile(part, flags, 0o660)
	if err != nil {
		return false, err
	}
	defer f.Close()

	m := a.mb
	m.update(job, func(j *mbJob) { j.Done, j.Total, j.Error = have, total, "" })
	buf := make([]byte, 256<<10)
	written := have
	lastTick, lastBytes := time.Now(), written
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(30 * time.Second)
			if _, werr := f.Write(buf[:n]); werr != nil {
				return false, werr
			}
			written += int64(n)
			if now := time.Now(); now.Sub(lastTick) >= 400*time.Millisecond {
				speed := float64(written-lastBytes) / now.Sub(lastTick).Seconds()
				lastTick, lastBytes = now, written
				w := written
				m.update(job, func(j *mbJob) { j.Done, j.Speed = w, speed })
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return false, rerr
		}
	}
	w := written
	m.update(job, func(j *mbJob) { j.Done, j.Speed = w, 0 })
	if total > 0 && written != total {
		return false, fmt.Errorf("the connection ended early (%d of %d bytes)", written, total)
	}
	return false, nil
}

// mbSaveCaptions saves MovieBox's own subtitles next to the video: English always,
// plus any other language in your preferred languages. They come from the same source
// as the video, so the timing already fits.
func (a *app) mbSaveCaptions(ctx context.Context, s *Sources, videoPath string) bool {
	if s == nil || len(s.Captions) == 0 {
		return false
	}
	want := map[string]bool{"en": true}
	for _, l := range a.store.Get().PreferredLangs {
		if code, ok := langWords[l]; ok {
			want[code] = true
		}
	}
	base := strings.TrimSuffix(videoPath, filepath.Ext(videoPath))
	saved := 0
	for _, c := range s.Captions {
		lan := strings.ToLower(strings.TrimSpace(c.Lan))
		if c.URL == "" || lan == "" || !want[lan] || saved >= 3 {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, "GET", c.URL, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := httpc.Do(req)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 || len(strings.TrimSpace(string(b))) < 20 {
			continue
		}
		ext := ".srt"
		if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(string(b), "\xef\xbb\xbf")), "WEBVTT") {
			ext = ".vtt"
		}
		out := base + "." + lan + ext
		if os.WriteFile(out, b, 0o660) == nil {
			saved++
		}
	}
	return saved > 0
}

// mbSaveStill turns the poster artwork into the video's library thumbnail.
// Any failure is fine: the library then makes a thumbnail from the video itself.
func (a *app) mbSaveStill(videoID, still string) {
	if still == "" {
		return
	}
	raw := still
	if pu, err := url.Parse(still); err == nil {
		if q := pu.Query().Get("u"); q != "" {
			raw = q
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !hostIsPublic(u.Hostname()) {
		return
	}
	out := a.thumbPath(videoID)
	if fileExists(out) {
		return
	}
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://movieboxhd.net/")
	resp, err := imgClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
		return
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return
	}
	src := strings.TrimSuffix(out, ".jpg") + ".src"
	f, err := os.Create(src)
	if err != nil {
		return
	}
	_, cerr := io.Copy(f, io.LimitReader(resp.Body, 10<<20))
	f.Close()
	defer os.Remove(src)
	if cerr != nil {
		return
	}
	tmp := strings.TrimSuffix(out, ".jpg") + ".part.jpg"
	if hasSlash(findBin("ffmpeg")) {
		if err := runFFmpeg([]string{"-y", "-v", "error", "-i", src, "-frames:v", "1",
			"-vf", "scale=480:-2", "-q:v", "5", tmp}); err == nil {
			if fi, e := os.Stat(tmp); e == nil && fi.Size() > 0 {
				_ = os.Rename(tmp, out)
				return
			}
		}
		_ = os.Remove(tmp)
	}
	// No ffmpeg (or it failed): keep the poster picture as it is.
	_ = os.Rename(src, out)
}



// ---------- persistence, launch, pause and resume ----------

// mbSavedJob is what is written to mb_jobs.json so unfinished downloads survive a restart.
type mbSavedJob struct {
	mbReq
	Key     string `json:"key"`
	Final   string `json:"final"`
	Root    string `json:"root"`
	Paused  bool   `json:"paused"`
	Quality int    `json:"quality"`
}

func (m *mbManager) jobsFile() string {
	return filepath.Join(filepath.Dir(m.path), "mb_jobs.json")
}

// saveJobsLocked writes every unfinished job. The caller holds m.mu.
func (m *mbManager) saveJobsLocked() {
	list := make([]*mbSavedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		if j.State == "error" {
			continue
		}
		list = append(list, &mbSavedJob{mbReq: j.mbReq, Key: j.Key, Final: j.Final,
			Root: j.root, Paused: j.paused, Quality: j.Quality})
		if j.Final != "" && !fileExists(mbMetaPath(j.Final)) {
			writeMBMeta(j.Final, mbMeta{mbReq: j.mbReq, Key: j.Key}) // survives an uninstall
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmp := m.jobsFile() + ".tmp"
	if os.WriteFile(tmp, b, 0o660) == nil {
		_ = os.Rename(tmp, m.jobsFile())
	}
}

// mbLaunch starts (or restarts) the download goroutine for a job.
func (a *app) mbLaunch(job *mbJob) {
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	a.mb.mu.Lock()
	job.cancel, job.exited = cancel, exited
	a.mb.mu.Unlock()
	go func() {
		defer close(exited)
		a.mbRun(ctx, job)
	}()
}

// mbResumeSaved runs once at startup and continues every download that was unfinished.
func (a *app) mbResumeSaved() {
	m := a.mb
	b, err := os.ReadFile(m.jobsFile())
	if err != nil {
		return
	}
	var list []*mbSavedJob
	if json.Unmarshal(b, &list) != nil {
		return
	}
	dirs := a.store.Get().VideoDirs
	for _, sj := range list {
		root := sj.Root
		if root == "" && len(dirs) > 0 {
			root = dirs[0]
		}
		if root == "" {
			continue
		}
		job := &mbJob{mbReq: sj.mbReq, Key: sj.Key, State: "queued", Quality: sj.Quality, Final: sj.Final, root: root}
		if sj.Paused {
			job.paused, job.State = true, "paused"
		}
		m.mu.Lock()
		if m.jobs[job.Key] != nil || (m.done[job.Key] != nil && fileExists(m.done[job.Key].File)) {
			m.mu.Unlock()
			continue
		}
		m.jobs[job.Key] = job
		m.mu.Unlock()
		if !sj.Paused {
			a.mbLaunch(job)
		}
	}
}

func (a *app) handleMBPause(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	m := a.mb
	m.mu.Lock()
	j := m.jobs[key]
	if j == nil || j.paused || j.State == "error" || j.State == "subtitles" {
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	j.paused, j.State, j.Speed, j.Error = true, "paused", 0, ""
	cancel := j.cancel
	m.saveJobsLocked()
	m.mu.Unlock()
	if cancel != nil {
		cancel() // the goroutine stops and keeps the .part file
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *app) handleMBResume(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	m := a.mb
	m.mu.Lock()
	j := m.jobs[key]
	if j == nil || !j.paused {
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	exited := j.exited
	m.mu.Unlock()
	// Wait until the old goroutine has fully stopped, so two writers never touch the same file.
	if exited != nil {
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
		}
	}
	m.mu.Lock()
	if m.jobs[key] != j || !j.paused {
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	j.paused, j.State, j.Error = false, "queued", ""
	m.saveJobsLocked()
	m.mu.Unlock()
	a.mbLaunch(j)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// mbMeta is saved next to every video (Name.mbmeta.json). It lives in the video folder, not in
// the app's private storage, so it survives an uninstall and lets the Downloaded list be rebuilt.
type mbMeta struct {
	mbReq
	Key     string `json:"key"`
	Done    bool   `json:"done"`
	Quality int    `json:"quality"`
	Sub     bool   `json:"sub"`
	At      int64  `json:"at"`
}

func mbMetaPath(final string) string {
	return strings.TrimSuffix(final, filepath.Ext(final)) + ".mbmeta.json"
}

func writeMBMeta(final string, mm mbMeta) {
	if final == "" {
		return
	}
	b, err := json.MarshalIndent(mm, "", "  ")
	if err != nil {
		return
	}
	p := mbMetaPath(final)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o660) == nil {
		_ = os.Rename(tmp, p)
	}
}

var (
	reLegacyMovie   = regexp.MustCompile(`^(.*) \((\d{4})\)$`)
	reLegacyEpisode = regexp.MustCompile(`(?i)S(\d{1,3})E(\d{1,3})$`)
)

func localID(title string, series bool) string {
	h := sha1.Sum([]byte(strings.ToLower(title) + "|" + strconv.FormatBool(series)))
	return "local-" + hex.EncodeToString(h[:6])
}

func hasSubtitleNear(file string) bool {
	ents, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return false
	}
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)) + "."
	for _, e := range ents {
		n := strings.ToLower(e.Name())
		if strings.HasPrefix(e.Name(), base) &&
			(strings.HasSuffix(n, ".srt") || strings.HasSuffix(n, ".vtt") || strings.HasSuffix(n, ".ass")) {
			return true
		}
	}
	return false
}

// mbRecover runs at startup. It rebuilds the Downloaded list and the unfinished downloads
// from the files on disk, for example after the app was uninstalled and installed again.
func (a *app) mbRecover() {
	changed := 0
	for _, root := range a.store.Get().VideoDirs {
		base := filepath.Join(root, "MovieBox")
		if _, err := os.Stat(base); err != nil {
			continue
		}
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			switch {
			case strings.HasSuffix(name, ".mbmeta.json"):
				if a.mbRecoverMeta(root, p) {
					changed++
				}
			case videoExt[strings.ToLower(filepath.Ext(name))]:
				if fileExists(mbMetaPath(p)) {
					return nil // handled through its .mbmeta.json
				}
				if a.mbRecoverLegacy(base, p) {
					changed++
				}
			}
			return nil
		})
	}
	if changed > 0 {
		m := a.mb
		m.mu.Lock()
		m.saveLocked()
		m.saveJobsLocked()
		m.mu.Unlock()
		log.Printf("moviebox: recovered %d download(s) from the video folder", changed)
		go a.rebuild()
	}
}

func (a *app) mbRecoverMeta(root, sidecar string) bool {
	b, err := os.ReadFile(sidecar)
	if err != nil {
		return false
	}
	var mm mbMeta
	if json.Unmarshal(b, &mm) != nil || mm.ID == "" {
		return false
	}
	if mm.Key == "" {
		mm.Key = mm.mbReq.key()
	}
	stem := strings.TrimSuffix(sidecar, ".mbmeta.json")
	video, final := "", ""
	for e := range videoExt {
		if video == "" && fileExists(stem+e) {
			video = stem + e
		}
		if final == "" && fileExists(stem+e+".part") {
			final = stem + e
		}
	}
	m := a.mb
	m.mu.Lock()
	if m.jobs[mm.Key] != nil {
		m.mu.Unlock()
		return false
	}
	if d := m.done[mm.Key]; d != nil && fileExists(d.File) {
		m.mu.Unlock()
		return false
	}
	if video != "" { // a finished file
		for _, d := range m.done {
			if d.File == video {
				m.mu.Unlock()
				return false
			}
		}
		fi, err := os.Stat(video)
		if err != nil {
			m.mu.Unlock()
			return false
		}
		at := mm.At
		if at == 0 {
			at = fi.ModTime().Unix()
		}
		m.done[mm.Key] = &mbDone{mbReq: mm.mbReq, Key: mm.Key, File: video, Size: fi.Size(),
			Quality: mm.Quality, Sub: mm.Sub || hasSubtitleNear(video), At: at}
		m.mu.Unlock()
		go a.mbSaveStill(makeID(video), mm.Still) // bring the poster back as the thumbnail
		return true
	}
	if final != "" { // an unfinished download: continue it from the .part file
		job := &mbJob{mbReq: mm.mbReq, Key: mm.Key, State: "queued", Quality: mm.Quality, Final: final, root: root}
		m.jobs[mm.Key] = job
		m.mu.Unlock()
		a.mbLaunch(job)
		return true
	}
	m.mu.Unlock()
	_ = os.Remove(sidecar) // nothing is left of this download
	return false
}

// mbRecoverLegacy handles videos saved before .mbmeta.json existed. Title, year, season and
// episode are read from the folder and file names this app chose.
func (a *app) mbRecoverLegacy(base, file string) bool {
	rel, err := filepath.Rel(base, file)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	stem := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	var req mbReq
	switch {
	case len(parts) == 3 && parts[0] == "Movies":
		title, year := parts[1], ""
		if mt := reLegacyMovie.FindStringSubmatch(title); mt != nil {
			title, year = mt[1], mt[2]
		}
		req = mbReq{Title: title, Year: year}
	case len(parts) == 4 && parts[0] == "Series":
		mt := reLegacyEpisode.FindStringSubmatch(stem)
		if mt == nil {
			return false
		}
		se, _ := strconv.Atoi(mt[1])
		ep, _ := strconv.Atoi(mt[2])
		req = mbReq{Title: parts[1], Series: true, Se: se, Ep: ep}
	default:
		return false
	}
	req.ID = localID(req.Title, req.Series)
	req.Cover = "/api/video/" + makeID(file) + "/thumb"
	key := req.key()
	fi, err := os.Stat(file)
	if err != nil {
		return false
	}
	m := a.mb
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.done {
		if d.File == file {
			return false
		}
	}
	if _, ok := m.done[key]; ok {
		return false
	}
	m.done[key] = &mbDone{mbReq: req, Key: key, File: file, Size: fi.Size(),
		Sub: hasSubtitleNear(file), At: fi.ModTime().Unix()}
	return true
}