package main

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Everything under this folder is browsable. "/" means the whole computer.
var filesRoot = envOr("TVPLAYER_FILES_ROOT", "/")

var audioExt = map[string]bool{".mp3": true, ".m4a": true, ".aac": true, ".flac": true,
	".wav": true, ".ogg": true, ".opus": true, ".wma": true}
var imageExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
	".webp": true, ".bmp": true}
var archiveExt = map[string]bool{".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true}
var docExt = map[string]bool{".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true,
	".ppt": true, ".pptx": true, ".txt": true, ".csv": true, ".epub": true, ".odt": true}

type fileEntry struct {
	Name string  `json:"name"`
	Path string  `json:"path"`
	Dir  bool    `json:"dir"`
	Size int64   `json:"size"`
	Mod  int64   `json:"mod"`
	Kind string  `json:"kind"`
	Vid  string  `json:"vid,omitempty"` // library id when the video is in the video library
	Pos  float64 `json:"pos,omitempty"`
	Dur  float64 `json:"dur,omitempty"`
	MB   bool    `json:"mb,omitempty"` // true when this video was downloaded from MovieBox
}

type filePlace struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type playNeighbor struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Label string `json:"label"`
}

func (a *app) registerFileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/files/list", a.handleFileList)
	mux.HandleFunc("GET /api/files/search", a.handleFileSearch)
	mux.HandleFunc("GET /api/files/check", a.handleFileCheck)
	mux.HandleFunc("GET /api/files/play", a.handleFilePlay)
	mux.HandleFunc("GET /api/files/download", a.handleFileDownload)
	mux.HandleFunc("GET /api/files/zip", a.handleFileZip)
	mux.HandleFunc("GET /api/files/thumb", a.handleFileThumb)
	mux.HandleFunc("POST /api/files/upload", a.handleFileUpload)
	mux.HandleFunc("POST /api/files/mkdir", a.handleFileMkdir)
}

// sharedDir is an Uploads folder next to the app's data. It is always writable by the server.
func (a *app) sharedDir() string {
	d := filepath.Join(filepath.Dir(a.uploadDir), "shared")
	_ = os.MkdirAll(d, 0o755)
	return d
}

// resolveFilePath cleans a path and makes sure it is inside filesRoot.
func resolveFilePath(p string) (string, error) {
	p = filepath.Clean(strings.TrimSpace(p))
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("Give a full path that starts with /.")
	}
	root := filepath.Clean(filesRoot)
	if p != root && !strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") {
		return "", fmt.Errorf("That folder is outside the shared area.")
	}
	return p, nil
}

func fileKind(name string, dir bool) string {
	if dir {
		return "folder"
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case videoExt[ext]:
		return "video"
	case audioExt[ext]:
		return "audio"
	case imageExt[ext]:
		return "image"
	case archiveExt[ext]:
		return "archive"
	case docExt[ext]:
		return "doc"
	}
	return "other"
}

func dirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".tvp-check-*")
	if err != nil {
		return err
	}
	n := f.Name()
	_ = f.Close()
	_ = os.Remove(n)
	return nil
}

func friendlyWriteErr(err error) string {
	switch {
	case os.IsPermission(err):
		return "The server is not allowed to write in this folder. Use the Uploads folder, or fix this folder's permissions."
	case os.IsNotExist(err):
		return "The destination folder no longer exists."
	}
	return "This folder cannot be written to: " + err.Error()
}

// makeEntry describes one file or folder, and links videos to the video library.
func (a *app) makeEntry(snap *snapshot, full, name string, fi os.FileInfo) fileEntry {
	e := fileEntry{Name: name, Path: full, Dir: fi.IsDir(), Size: fi.Size(),
		Mod: fi.ModTime().Unix(), Kind: fileKind(name, fi.IsDir())}
	if e.Kind == "video" && a.mb != nil {
		e.MB = a.mb.isDownloaded(full)
	}
	if e.Kind == "video" && snap != nil {
		id := makeID(full)
		if snap.videoByID[id] != nil {
			e.Vid = id
			if p := a.state.Get(id).Progress; p != nil {
				e.Pos, e.Dur = p.T, p.D
			}
		}
	}
	return e
}

// filePlaces lists quick-jump folders: the computer, uploads, home, phone storage, flash drives and SD cards.
func (a *app) filePlaces() []filePlace {
	out := []filePlace{}
	seen := map[string]bool{}
	add := func(name, p string) {
		rp, err := resolveFilePath(p)
		if err != nil || seen[rp] {
			return
		}
		if fi, err := os.Stat(rp); err == nil && fi.IsDir() {
			seen[rp] = true
			out = append(out, filePlace{Name: name, Path: rp})
		}
	}
	add("Computer", filesRoot)
	add("Uploads", a.sharedDir())
	if dirs := a.store.Get().VideoDirs; len(dirs) > 0 {
		add("MovieBox downloads", filepath.Join(dirs[0], "MovieBox"))
	}
	if h, err := os.UserHomeDir(); err == nil {
		add("Home", h)
	}
	add("Phone storage", "/storage/emulated/0")
	for _, base := range []string{"/storage", "/media", "/mnt", "/run/media", "/Volumes"} {
		des, _ := os.ReadDir(base)
		for _, d := range des {
			sub := filepath.Join(base, d.Name())
			if base == "/media" || base == "/run/media" {
				kids, _ := os.ReadDir(sub)
				for _, k := range kids {
					add("Drive: "+k.Name(), filepath.Join(sub, k.Name()))
				}
				continue
			}
			if d.Name() == "emulated" || d.Name() == "self" {
				continue
			}
			add("Drive: "+d.Name(), sub)
		}
	}
	return out
}

func (a *app) handleFileList(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		raw = a.sharedDir()
		if _, e := resolveFilePath(raw); e != nil {
			raw = filesRoot
		}
	}
	p, err := resolveFilePath(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		writeError(w, http.StatusNotFound, "That folder does not exist.")
		return
	}
	des, err := os.ReadDir(p)
	if err != nil {
		writeError(w, http.StatusForbidden, "This folder cannot be opened. Check its permissions.")
		return
	}
	showHidden := r.URL.Query().Get("hidden") == "1"
	snap := a.current()
	out := make([]fileEntry, 0, len(des))
	for _, d := range des {
		name := d.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(p, name)
		fi, err := d.Info()
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			fi, err = os.Stat(full)
		}
		if err != nil {
			continue
		}
		out = append(out, a.makeEntry(snap, full, name, fi))
	}
	parent := filepath.Dir(p)
	if p == filepath.Clean(filesRoot) {
		parent = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": p, "parent": parent, "entries": out, "places": a.filePlaces(),
	})
}

// handleFileSearch searches file and folder names below a folder (all sub-folders).
func (a *app) handleFileSearch(w http.ResponseWriter, r *http.Request) {
	base, err := resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	kind := r.URL.Query().Get("kind")
	if q == "" && (kind == "" || kind == "all") {
		writeError(w, http.StatusBadRequest, "Type something to search for.")
		return
	}
	snap := a.current()
	deadline := time.Now().Add(8 * time.Second)
	out := []fileEntry{}
	truncated := false
	_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if time.Now().After(deadline) || len(out) >= 500 {
			truncated = true
			return fs.SkipAll
		}
		if path == base {
			return nil
		}
		name := d.Name()
		if d.IsDir() && (path == "/proc" || path == "/sys" || path == "/dev") {
			return filepath.SkipDir
		}
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fi, e := d.Info()
		if e != nil {
			return nil
		}
		isDir := d.IsDir()
		if !isDir && !fi.Mode().IsRegular() {
			return nil
		}
		k := fileKind(name, isDir)
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			return nil
		}
		if kind != "" && kind != "all" && k != kind {
			return nil
		}
		out = append(out, a.makeEntry(snap, path, name, fi))
		return nil
	})
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "truncated": truncated})
}

// handleFileCheck tells the page, before anything is sent, whether the server can write to a folder.
func (a *app) handleFileCheck(w http.ResponseWriter, r *http.Request) {
	p, err := resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		writeError(w, http.StatusNotFound, "The destination folder does not exist.")
		return
	}
	if err := dirWritable(p); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": friendlyWriteErr(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleFilePlay gives the page everything the video player needs for one library video.
func (a *app) handleFilePlay(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		writeError(w, http.StatusServiceUnavailable, "The library is still loading.")
		return
	}
	p, err := resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	v := snap.videoByID[makeID(p)]
	if v == nil {
		writeError(w, http.StatusNotFound, "That video is not in the library.")
		return
	}
	vs := a.state.Get(v.ID)
	sub, off := chosenSub(snap, v, vs)
	label := v.Title
	if v.Kind == "episode" {
		label = v.Group + " " + v.Title
	}
	var prev, next *playNeighbor
	for i, x := range snap.Videos {
		if x.ID != v.ID {
			continue
		}
		nb := func(o *Video) *playNeighbor {
			if o.Kind != v.Kind || o.Group != v.Group || v.Kind != "episode" {
				return nil
			}
			l := o.Group + " " + o.Title
			return &playNeighbor{ID: o.ID, Path: o.Path, Label: l}
		}
		if i > 0 {
			prev = nb(snap.Videos[i-1])
		}
		if i+1 < len(snap.Videos) {
			next = nb(snap.Videos[i+1])
		}
		break
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": v.ID, "name": v.Name, "label": label, "kind": v.Kind,
		"progress": vs.Progress, "prefs": vs.SubPrefs, "sub": sub, "subOff": off,
		"prev": prev, "next": next, "subtitleSize": a.store.Get().SubtitleSize,
	})
}

func (a *app) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	p, err := resolveFilePath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeError(w, http.StatusNotFound, "This file can no longer be opened.")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "Folders must be downloaded as a ZIP.")
		return
	}
	name := filepath.Base(p)
	disp := "attachment"
	if r.URL.Query().Get("inline") == "1" {
		if k := fileKind(name, false); k == "video" || k == "audio" || k == "image" {
			disp = "inline" // only media is ever shown in the browser
		}
	}
	if cd := mime.FormatMediaType(disp, map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(p)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, name, fi.ModTime(), f) // resume, seeking and zero-copy sending
}

func zipAddFile(zw *zip.Writer, full, name string, buf []byte) {
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	f, err := os.Open(full)
	if err != nil {
		return
	}
	defer f.Close()
	h, err := zip.FileInfoHeader(fi)
	if err != nil {
		return
	}
	h.Name = filepath.ToSlash(name)
	h.Method = zip.Store // no compression: much faster, media is already compressed
	wr, err := zw.CreateHeader(h)
	if err != nil {
		return
	}
	_, _ = io.CopyBuffer(wr, f, buf)
}

// handleFileZip streams any mix of files and folders as one ZIP: /api/files/zip?p=A&p=B&name=x.zip
func (a *app) handleFileZip(w http.ResponseWriter, r *http.Request) {
	var paths []string
	for _, raw := range r.URL.Query()["p"] {
		p, err := resolveFilePath(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, err := os.Stat(p); err != nil {
			writeError(w, http.StatusNotFound, "Something you selected no longer exists.")
			return
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		writeError(w, http.StatusBadRequest, "Nothing was selected.")
		return
	}
	name := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == '"' || r < 32 {
			return '_'
		}
		return r
	}, r.URL.Query().Get("name"))
	if strings.TrimSpace(name) == "" {
		name = "files.zip"
	}
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")

	bw := bufio.NewWriterSize(w, 1<<20)
	zw := zip.NewWriter(bw)
	buf := make([]byte, 512<<10)
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !fi.IsDir() {
			zipAddFile(zw, p, filepath.Base(p), buf)
			continue
		}
		base := filepath.Dir(p)
		_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if r.Context().Err() != nil {
				return r.Context().Err()
			}
			if err != nil {
				return nil
			}
			rel, e := filepath.Rel(base, path)
			if e != nil {
				return nil
			}
			if d.IsDir() {
				_, _ = zw.Create(filepath.ToSlash(rel) + "/")
				return nil
			}
			zipAddFile(zw, path, rel, buf)
			return nil
		})
	}
	_ = zw.Close()
	_ = bw.Flush()
}

func uniqueName(dir, name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	cand := name
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, cand)); os.IsNotExist(err) {
			break
		}
		cand = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	return filepath.Join(dir, cand)
}

// handleFileUpload takes one raw file per request (fast, no memory use):
// POST /api/files/upload?path=DIR&name=file.ext&rel=sub/folder
// Existing files are never overwritten; a " (1)" is added instead.
func (a *app) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	// Reading the body before answering lets the browser see the real error message
	// instead of a bare "network error".
	fail := func(status int, msg string) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 64<<20))
		writeError(w, status, msg)
	}
	q := r.URL.Query()
	dir, err := resolveFilePath(q.Get("path"))
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		fail(http.StatusNotFound, "The destination folder does not exist.")
		return
	}
	name := filepath.Base(strings.ReplaceAll(q.Get("name"), "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" {
		fail(http.StatusBadRequest, "The file name is not valid.")
		return
	}
	target := dir
	if rel := strings.Trim(filepath.ToSlash(q.Get("rel")), "/"); rel != "" {
		for _, part := range strings.Split(rel, "/") {
			if part == "" || part == "." || part == ".." {
				fail(http.StatusBadRequest, "The folder name is not valid.")
				return
			}
		}
		target = filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(target, 0o755); err != nil {
			fail(http.StatusInternalServerError, friendlyWriteErr(err))
			return
		}
	}
	final := uniqueName(target, name)
	part := final + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		fail(http.StatusInternalServerError, friendlyWriteErr(err))
		return
	}
	_, err = io.CopyBuffer(f, r.Body, make([]byte, 1<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(part)
		writeError(w, http.StatusInternalServerError, "The upload was interrupted: "+err.Error())
		return
	}
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		writeError(w, http.StatusInternalServerError, "The file could not be saved.")
		return
	}
	ext := strings.ToLower(filepath.Ext(final))
	if videoExt[ext] || subExt[ext] {
		a.requestRescan()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": filepath.Base(final)})
}

func (a *app) handleFileMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	dir, err := resolveFilePath(in.Path)
	name := strings.TrimSpace(in.Name)
	if err != nil || name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		writeError(w, http.StatusBadRequest, "That folder name is not valid.")
		return
	}
	if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
		writeError(w, http.StatusBadRequest, "The folder could not be created: "+friendlyWriteErr(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleFileThumb makes a thumbnail for any video or picture by path.
func (a *app) handleFileThumb(w http.ResponseWriter, r *http.Request) {
	p, err := resolveFilePath(r.URL.Query().Get("path"))
	if err != nil || !fileExists(p) {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(p))
	switch {
	case videoExt[ext]:
		a.serveThumb(w, r, makeID(p), p, false)
	case imageExt[ext]:
		a.serveThumb(w, r, makeID(p), p, true)
	default:
		http.NotFound(w, r)
	}
}