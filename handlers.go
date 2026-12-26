package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"net"
	"os/exec"
	"path/filepath"
	"context"
	"strings"
	"regexp"
	"strconv"

	"time"
	"errors"
	"unicode"
	"log"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"embed"
	"sync"
)

const maxUploadBytes = 30 << 20

// videoOut is one video as the player sees it.
type videoOut struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	Group    string    `json:"group"`
	Title    string    `json:"title"`
	Season   int       `json:"season"`
	Episode  int       `json:"episode"`
	Size     int64     `json:"size"`
	Sub      *subOut   `json:"sub"`
	SubOff   bool      `json:"subOff"`
	Progress *Progress `json:"progress"`
	SubPrefs *SubPrefs `json:"subPrefs"`
}

// subOut describes the subtitle file that is in use.
type subOut struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Rel   string `json:"rel"`
	Lang  string `json:"lang"`
	Guess bool   `json:"guess"`
}

type subListOut struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Rel  string `json:"rel"`
	Lang string `json:"lang"`
}

func subRefOf(s *Subtitle, guess bool) *subOut {
	return &subOut{ID: s.ID, Name: s.Name, Rel: s.Rel, Lang: s.mi.Lang, Guess: guess}
}

// chosenSub returns the subtitle in use for a video, and whether the user turned subtitles off.
// A manual choice wins, then the automatic match.
func chosenSub(snap *snapshot, v *Video, vs VideoState) (*subOut, bool) {
	if vs.Sub == "none" {
		return nil, true
	}
	if vs.Sub != "" {
		if s := snap.subByID[vs.Sub]; s != nil {
			return subRefOf(s, false), false
		}
	}
	if v.auto.sub != nil {
		return subRefOf(v.auto.sub, v.auto.guess), false
	}
	return nil, false
}

func (a *app) videoFor(w http.ResponseWriter, r *http.Request) (*snapshot, *Video, bool) {
	snap := a.current()
	if snap == nil {
		writeError(w, http.StatusServiceUnavailable, "The library is still loading.")
		return nil, nil, false
	}
	v := snap.videoByID[r.PathValue("id")]
	if v == nil {
		writeError(w, http.StatusNotFound, "That video is not in the library.")
		return nil, nil, false
	}
	return snap, v, true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "The request could not be read.")
		return false
	}
	return true
}

func (a *app) handleLibrary(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		writeError(w, http.StatusServiceUnavailable, "The library is still loading.")
		return
	}
	out := make([]videoOut, 0, len(snap.Videos))
	for _, v := range snap.Videos {
		vs := a.state.Get(v.ID)
		sub, off := chosenSub(snap, v, vs)
		out = append(out, videoOut{
			ID:       v.ID,
			Name:     v.Name,
			Kind:     v.Kind,
			Group:    v.Group,
			Title:    v.Title,
			Season:   v.Season,
			Episode:  v.Episode,
			Size:     v.Size,
			Sub:      sub,
			SubOff:   off,
			Progress: vs.Progress,
			SubPrefs: vs.SubPrefs,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"videos":        out,
		"subtitleCount": len(snap.Subs),
		"scanned":       snap.Scanned,
	})
}

func (a *app) handleSubtitles(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		writeError(w, http.StatusServiceUnavailable, "The library is still loading.")
		return
	}
	out := make([]subListOut, 0, len(snap.Subs))
	for _, s := range snap.Subs {
		out = append(out, subListOut{ID: s.ID, Name: s.Name, Rel: s.Rel, Lang: s.mi.Lang})
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *app) handleStream(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	a.fetchOneNow(v)
	path, mime := v.Path, videoMIME(v.Path)
	if cp := a.cachePath(v.ID); fileExists(cp) {
		path, mime = cp, "video/mp4"
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "This file can no longer be opened.", http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.Error(w, "This file can no longer be opened.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, v.Name, fi.ModTime(), f)
}

// fetchOneNow starts a background fetch for a video being played that has no subtitle yet.
// It never touches a video you picked a subtitle for, and it never blocks playback.
func (a *app) fetchOneNow(v *Video) {
	if snap := a.current(); snap == nil || (v.auto.sub != nil && !v.auto.guess) || a.hasManualChoice(snap, v.ID) {
		return
	}
	if !a.subFetch.shouldTry(v.ID) {
		return
	}
	a.subFetch.markTried(v.ID)
	keys := a.store.Get().OpenSubtitlesKeys
	go func() {
		err := a.subFetch.tryBest(v, keys, a.uploadDir)
		if err == nil {
			log.Printf("subtitle downloaded on play: %s", v.Name)
			a.rebuild()
			go a.presyncFetched()
			return
		}
		log.Printf("subtitle fetch on play %s: %v", v.Name, err)
		msg := err.Error()
		definitive := strings.Contains(msg, "no confidently") ||
			strings.Contains(msg, "does not fit") ||
			strings.Contains(msg, "too few")
		if !definitive {
			// Network trouble: allow another try after a minute, not on every request.
			time.Sleep(60 * time.Second)
			a.subFetch.unmarkTried(v.ID)
		}
	}()
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func (a *app) handleCues(w http.ResponseWriter, r *http.Request) {
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	sub, _ := chosenSub(snap, v, a.state.Get(v.ID))
	if sub == nil {
		writeJSON(w, http.StatusOK, map[string]any{"cues": []subCue{}, "sub": nil})
		return
	}
	s := snap.subByID[sub.ID]
	cues, err := a.cuesFor(v, s)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "This subtitle file could not be read.")
		return
	}
	if cues == nil {
		cues = []subCue{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cues": cues, "sub": sub})
}

func (a *app) handleSetSub(w http.ResponseWriter, r *http.Request) {
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Sub string `json:"sub"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	val := in.Sub
	switch {
	case val == "auto":
		val = ""
	case val == "none":
		// subtitles off
	case snap.subByID[val] != nil:
		// a known subtitle file
	default:
		writeError(w, http.StatusBadRequest, "That subtitle file is not in the library.")
		return
	}
	if err := a.state.update(v.ID, func(vs *VideoState) { vs.Sub = val }); err != nil {
		writeError(w, http.StatusInternalServerError, "The choice could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *app) handleUpload(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
		writeError(w, http.StatusBadRequest, "The file is too large or the upload was broken.")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "Choose a subtitle file first.")
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	if !subExt[ext] {
		writeError(w, http.StatusBadRequest, "Only .srt, .vtt, .ass and .ssa files can be uploaded.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxUploadBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "The file could not be read.")
		return
	}
	if len(parseSubtitle(decodeText(data))) == 0 {
		writeError(w, http.StatusBadRequest, "This file has no readable subtitles.")
		return
	}

	name := safeBase(v.Name) + ".uploaded." + v.ID + ext
	path := filepath.Join(a.uploadDir, name)
	if err := os.WriteFile(path, data, 0o640); err != nil {
		writeError(w, http.StatusInternalServerError, "The file could not be saved.")
		return
	}

	// Rebuild first so the new file is in the library before it is selected.
	a.rebuild()
	id := makeID(path)
	if err := a.state.update(v.ID, func(vs *VideoState) { vs.Sub = id }); err != nil {
		writeError(w, http.StatusInternalServerError, "The choice could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (a *app) handleSubPrefs(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Offset float64 `json:"offset"`
		Scale  float64 `json:"scale"`
		On     bool    `json:"on"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if !(in.Scale >= 0.5 && in.Scale <= 2) {
		in.Scale = 1
	}
	if !(in.Offset >= -3600 && in.Offset <= 3600) {
		in.Offset = 0
	}
	prefs := &SubPrefs{Offset: in.Offset, Scale: in.Scale, On: in.On}
	if err := a.state.update(v.ID, func(vs *VideoState) { vs.SubPrefs = prefs }); err != nil {
		writeError(w, http.StatusInternalServerError, "The settings could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *app) handleProgress(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	var in struct {
		T float64 `json:"t"`
		D float64 `json:"d"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if !(in.D > 0) || !(in.T >= 0) {
		writeError(w, http.StatusBadRequest, "The position is not valid.")
		return
	}
	if in.T > in.D {
		in.T = in.D
	}
	p := &Progress{T: in.T, D: in.D, At: time.Now().Unix()}
	if err := a.state.update(v.ID, func(vs *VideoState) { vs.Progress = p }); err != nil {
		writeError(w, http.StatusInternalServerError, "The position could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *app) handleRescan(w http.ResponseWriter, r *http.Request) {
	snap := a.rebuild()
	writeJSON(w, http.StatusOK, map[string]int{
		"videos":    len(snap.Videos),
		"subtitles": len(snap.Subs),
	})
}

// videoMIME gives the browser a content type for the file. Browsers decide what they can
// play from the codecs inside the file, so this is only a hint.
func videoMIME(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".mov":
		return "video/quicktime"
	default:
		return "video/mp4"
	}
}

// safeBase turns a file name into something safe to use inside another file name.
func safeBase(name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	var b strings.Builder
	for _, r := range base {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == ' ' || r == '(' || r == ')' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := []rune(strings.TrimSpace(b.String()))
	if len(out) == 0 {
		return "subtitle"
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return string(out)
}



type subOption struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Default bool   `json:"default"`
	Rel     string `json:"rel"`
}

// handleSubOptions lists the subtitles the app downloaded for one video, best match first.
func (a *app) handleSubOptions(w http.ResponseWriter, r *http.Request) {
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	out := []subOption{}
	for _, s := range snap.Subs {
		if !isFetchedSub(s) || !strings.Contains(s.Name, "."+v.ID+".") {
			continue
		}
		o := subOption{ID: s.ID, Rel: s.Rel, Source: "Subtitle", Default: strings.Contains(s.Name, ".a-default.")}
		switch {
		case strings.Contains(s.Name, ".opensubtitles."):
			o.Source = "OpenSubtitles"
		case strings.Contains(s.Name, ".subtitlecat."):
			o.Source = "SubtitleCat"
		}
		if o.Default {
			out = append([]subOption{o}, out...)
		} else {
			out = append(out, o)
		}
	}
	writeJSON(w, http.StatusOK, out)
}


type mediaInfo struct {
	Title   string
	Tokens  map[string]bool
	HasEp   bool
	Season  int
	Episode int
	Year    int
	Lang    string
}

// langWords maps language words found in names to a short code.
var langWords = map[string]string{
	"en": "en", "eng": "en", "english": "en",
	"fr": "fr", "fre": "fr", "fra": "fr", "french": "fr",
	"es": "es", "spa": "es", "spanish": "es",
	"pt": "pt", "por": "pt", "portuguese": "pt",
	"ger": "de", "deu": "de", "german": "de",
	"ita": "it", "italian": "it",
	"ara": "ar", "arabic": "ar",
	"dut": "nl", "nld": "nl", "dutch": "nl",
	"swe": "sv", "swedish": "sv",
	"pol": "pl", "polish": "pl",
	"rus": "ru", "russian": "ru",
	"tur": "tr", "turkish": "tr",
	"chi": "zh", "zho": "zh", "chinese": "zh",
	"kor": "ko", "korean": "ko",
	"jpn": "ja", "japanese": "ja",
	"hin": "hi", "hindi": "hi",
	"gre": "el", "ell": "el", "greek": "el",
}

// junkWords are release tags, codecs, file types and folder words that are never part of a title.
var junkWords = map[string]bool{
	"240p": true, "360p": true, "480p": true, "576p": true, "720p": true, "1080p": true, "2160p": true, "4k": true,
	"uhd": true, "hdr": true, "hdr10": true, "dv": true,
	"hevc": true, "x264": true, "x265": true, "h264": true, "h265": true, "avc": true,
	"xvid": true, "divx": true, "aac": true, "ac3": true, "eac3": true, "ddp": true,
	"dts": true, "truehd": true, "flac": true, "mp3": true,
	"bluray": true, "brrip": true, "bdrip": true, "dvdrip": true, "dvd": true,
	"webrip": true, "webdl": true, "web": true, "hdtv": true, "remux": true,
	"proper": true, "repack": true, "internal": true, "limited": true,
	"extended": true, "unrated": true, "multi": true, "dual": true,
	"yts": true, "yify": true, "rarbg": true, "sample": true,
	"hd": true, "fhd": true, "rip": true,
	"srt": true, "vtt": true, "ass": true, "ssa": true,
	"mkv": true, "mp4": true, "avi": true,
	"sdh": true, "cc": true, "forced": true,
	"season": true, "series": true, "episode": true, "disc": true, "part": true,
	"subs": true, "sub": true, "subtitle": true, "subtitles": true, "extras": true,
	"uploaded": true,
}

var (
	reSxE       = regexp.MustCompile(`(?:^| )s(\d{1,2}) ?e(\d{1,3})(?: |$)`)
	reNxM       = regexp.MustCompile(`(?:^| )(\d{1,2})x(\d{1,3})(?: |$)`)
	reEpNum     = regexp.MustCompile(`(?i)^(?:episode|ep|e)?[ ._-]*(\d{1,3})(?:[^0-9].*)?$`)
	reSeasonDir = regexp.MustCompile(`(?i)^(?:season|series|s)[ ._-]*(\d{1,2})$`)
)

// normalize lower-cases a name and turns every separator into a single space.
// Apostrophes are dropped, so "Ocean's" becomes "oceans".
func normalize(s string) string {
	var b strings.Builder
	space := true
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		case r == '\'' || r == '’':
			// drop it
		case !space:
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// words returns the normalized words of s.
func words(s string) []string {
	return strings.Fields(normalize(s))
}

// analyze extracts the title, season/episode, year, language and title tokens from a name.
func analyze(name string) mediaInfo {
	n := normalize(name)
	mi := mediaInfo{Tokens: map[string]bool{}}
	cut := len(n)

	if m := reSxE.FindStringSubmatchIndex(n); m != nil {
		mi.HasEp = true
		mi.Season, _ = strconv.Atoi(n[m[2]:m[3]])
		mi.Episode, _ = strconv.Atoi(n[m[4]:m[5]])
		cut = m[0]
	} else if m := reNxM.FindStringSubmatchIndex(n); m != nil {
		mi.HasEp = true
		mi.Season, _ = strconv.Atoi(n[m[2]:m[3]])
		mi.Episode, _ = strconv.Atoi(n[m[4]:m[5]])
		cut = m[0]
	}

	head := strings.Fields(n[:cut])
	all := strings.Fields(n)

	// The title is the words before the first junk word, year or language word.
	var title []string
	for i, w := range head {
		if junkWords[w] || (i > 0 && (isYear(w) || langWords[w] != "")) {
			break
		}
		title = append(title, w)
	}
	// If that left nothing, keep every word that is not junk.
	if len(title) == 0 {
		for _, w := range head {
			if !junkWords[w] && !isYear(w) && langWords[w] == "" {
				title = append(title, w)
			}
		}
	}
	for _, w := range title {
		mi.Tokens[w] = true
	}
	mi.Title = titleCase(strings.Join(title, " "))

	for i, w := range all {
		if i > 0 && isYear(w) {
			mi.Year, _ = strconv.Atoi(w)
			break
		}
	}

	for i, w := range all {
		if code, ok := langWords[w]; ok && (i > 0 || len(all) == 1) {
			mi.Lang = code
			break
		}
	}

	return mi
}

// epKey packs a season and episode number into one map key.
func epKey(season, episode int) int {
	return season*1000 + episode
}

// overlap returns how much of a is found in b (ratio) and the Jaccard similarity of the two sets.
func overlap(a, b map[string]bool) (ratio, jac float64) {
	if len(a) == 0 || len(b) == 0 {
		return 0, 0
	}
	inter := 0
	for t := range a {
		if b[t] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	return float64(inter) / float64(len(a)), float64(inter) / float64(union)
}

func isYear(w string) bool {
	if len(w) != 4 {
		return false
	}
	n, err := strconv.Atoi(w)
	return err == nil && n >= 1900 && n <= 2099
}

func titleCase(s string) string {
	parts := strings.Fields(s)
	for i, p := range parts {
		r := []rune(p)
		r[0] = unicode.ToUpper(r[0])
		parts[i] = string(r)
	}
	return strings.Join(parts, " ")
}



var videoExt = map[string]bool{
	".mp4": true, ".m4v": true, ".mkv": true, ".webm": true, ".mov": true, ".avi": true,
	".3gp": true, ".ts": true, ".mpg": true, ".mpeg": true, ".wmv": true, ".flv": true,
}

var subExt = map[string]bool{".srt": true, ".vtt": true, ".ass": true, ".ssa": true}

// Video is a playable file found in a video folder.
type Video struct {
	ID      string
	Name    string
	Path    string
	Dir     string
	Group   string // series title for episodes, empty for movies
	Kind    string // "episode" or "movie"
	Title   string // "S02 E01" or "Inception (2010)"
	Season  int
	Episode int
	Year    int
	Size    int64

	mi   mediaInfo
	auto subMatch
}

// Subtitle is a subtitle file found in a subtitle folder or next to a video.
type Subtitle struct {
	ID   string
	Name string
	Rel  string // path relative to its folder, for display
	Path string
	Dir  string
	mi   mediaInfo
}

type subMatch struct {
	sub   *Subtitle
	score int
	guess bool
}

type snapshot struct {
	Videos    []*Video
	Subs      []*Subtitle
	videoByID map[string]*Video
	subByID   map[string]*Subtitle
	Scanned   time.Time
}

// Match strength, from weakest to strongest.
const (
	stRejected = iota
	stWeak
	stOK
	stStrong
)

func makeID(path string) string {
	h := sha1.Sum([]byte(path))
	return hex.EncodeToString(h[:8])
}

// buildLibrary walks all folders and matches every video with its best subtitle.
func buildLibrary(cfg Config) *snapshot {
	prefs := map[string]bool{}
	for _, p := range cfg.PreferredLangs {
		if code, ok := langWords[p]; ok {
			prefs[code] = true
		} else {
			prefs[p] = true
		}
	}

	roots := uniqStrings(append(append([]string{}, cfg.VideoDirs...), cfg.SubtitleDirs...))
	var vids []*Video
	var subs []*Subtitle
	seen := map[string]bool{}

	for _, root := range roots {
		// /sdcard and similar folders are symlinks, and WalkDir does not follow them.
		// Walk the real folder but keep every path under the folder name you configured.
		walkRoot := root
		if r, err := filepath.EvalSymlinks(root); err == nil && r != "" {
			walkRoot = r
		}
		_ = filepath.WalkDir(walkRoot, func(real string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable entries are skipped, never fatal
			}
			path := real
			if walkRoot != root {
				path = root + strings.TrimPrefix(real, walkRoot)
			}
			if d.IsDir() {
				if real != walkRoot && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(path))
			isVid, isSub := videoExt[ext], subExt[ext]
			if (!isVid && !isSub) || seen[path] {
				return nil
			}
			seen[path] = true
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			if isSub {
				subs = append(subs, newSubtitle(path, root))
			} else if !underAny(path, cfg.SubtitleDirs) || underAny(path, cfg.VideoDirs) {
				vids = append(vids, newVideo(path, root, info.Size()))
			}
			return nil
		})
	}

	// Indexes make candidate lookup fast on large libraries.
	byTok := map[string][]int{}
	byKey := map[int][]int{}
	byDir := map[string][]int{}
	for i, s := range subs {
		for t := range s.mi.Tokens {
			byTok[t] = append(byTok[t], i)
		}
		if s.mi.HasEp {
			k := epKey(s.mi.Season, s.mi.Episode)
			byKey[k] = append(byKey[k], i)
		}
		byDir[s.Dir] = append(byDir[s.Dir], i)
	}
	for _, v := range vids {
		v.auto = bestMatch(v, subs, byTok, byKey, byDir, prefs)
	}

	sort.Slice(vids, func(i, j int) bool { return videoLess(vids[i], vids[j]) })
	sort.Slice(subs, func(i, j int) bool { return subs[i].Rel < subs[j].Rel })

	snap := &snapshot{
		Videos:    vids,
		Subs:      subs,
		videoByID: make(map[string]*Video, len(vids)),
		subByID:   make(map[string]*Subtitle, len(subs)),
		Scanned:   time.Now(),
	}
	for _, v := range vids {
		snap.videoByID[v.ID] = v
	}
	for _, s := range subs {
		snap.subByID[s.ID] = s
	}
	return snap
}

func newVideo(path, root string, size int64) *Video {
	name := filepath.Base(path)
	base := strings.TrimSuffix(name, filepath.Ext(name))
	dir := filepath.Dir(path)
	mi := analyze(base)

	// Bare files such as "S02E01.mkv" get their title from the folder names.
	for d, i := dir, 0; len(mi.Tokens) == 0 && i < 3 && strings.HasPrefix(d, root); i, d = i+1, filepath.Dir(d) {
		pm := analyze(filepath.Base(d))
		for t := range pm.Tokens {
			mi.Tokens[t] = true
		}
		if mi.Title == "" {
			mi.Title = pm.Title
		}
		if !mi.HasEp && pm.HasEp {
			mi.HasEp, mi.Season, mi.Episode = true, pm.Season, pm.Episode
		}
		if mi.Year == 0 {
			mi.Year = pm.Year
		}
	}

	title := mi.Title
	if title == "" {
		title = strings.Join(words(base), " ")
	}
	if title == "" {
		title = base
	}

	v := &Video{
		ID:      makeID(path),
		Name:    name,
		Path:    path,
		Dir:     dir,
		Size:    size,
		Season:  mi.Season,
		Episode: mi.Episode,
		Year:    mi.Year,
		mi:      mi,
	}
	if mi.HasEp {
		v.Kind = "episode"
		v.Group = title
		v.Title = fmt.Sprintf("S%02d E%02d", mi.Season, mi.Episode)
	} else {
		v.Kind = "movie"
		v.Title = title
		if mi.Year != 0 {
			v.Title = fmt.Sprintf("%s (%d)", title, mi.Year)
		}
	}
	return v
}

func newSubtitle(path, root string) *Subtitle {
	name := filepath.Base(path)
	base := strings.TrimSuffix(name, filepath.Ext(name))
	dir := filepath.Dir(path)
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		rel = "."
	}
	var comps []string
	if rel != "." {
		comps = strings.Split(filepath.ToSlash(rel), "/")
	}

	mi := analyze(stripFetchTag(base))
	// Folder names contribute title tokens, year and language (e.g. "Fringe_S2_E1/", "English/").
	for _, c := range comps {
		cm := analyze(c)
		for t := range cm.Tokens {
			mi.Tokens[t] = true
		}
		if mi.Year == 0 {
			mi.Year = cm.Year
		}
		if mi.Lang == "" {
			mi.Lang = cm.Lang
		}
	}
	// Episode key from the nearest folder that has one.
	if !mi.HasEp {
		for i := len(comps) - 1; i >= 0; i-- {
			if cm := analyze(comps[i]); cm.HasEp {
				mi.HasEp, mi.Season, mi.Episode = true, cm.Season, cm.Episode
				break
			}
		}
	}
	// "Season 2/01.srt" style: a bare number inside a season folder.
	if !mi.HasEp {
		if m := reEpNum.FindStringSubmatch(strings.ToLower(strings.TrimSpace(base))); m != nil {
			for i := len(comps) - 1; i >= 0; i-- {
				if sm := reSeasonDir.FindStringSubmatch(comps[i]); sm != nil {
					mi.HasEp = true
					mi.Season, _ = strconv.Atoi(sm[1])
					mi.Episode, _ = strconv.Atoi(m[1])
					break
				}
			}
		}
	}

	return &Subtitle{
		ID:   makeID(path),
		Name: name,
		Rel:  filepath.ToSlash(filepath.Join(rel, name)),
		Path: path,
		Dir:  dir,
		mi:   mi,
	}
}

// bestMatch picks the most likely subtitle for a video. It always returns the best
// candidate it can find, marking low-confidence picks as guesses instead of giving up.
func bestMatch(v *Video, subs []*Subtitle, byTok map[string][]int, byKey map[int][]int,
	byDir map[string][]int, prefs map[string]bool) subMatch {

	cand := map[int]bool{}
	for t := range v.mi.Tokens {
		for _, i := range byTok[t] {
			cand[i] = true
		}
	}
	if v.mi.HasEp {
		for _, i := range byKey[epKey(v.mi.Season, v.mi.Episode)] {
			cand[i] = true
		}
	}
	for _, i := range byDir[v.Dir] {
		cand[i] = true
	}

	best := subMatch{}
	bestStatus := stRejected
	for i := range cand {
		s := subs[i]
		score, status := scoreMatch(v, s, prefs)
		if status == stRejected {
			continue
		}
		better := status > bestStatus ||
			(status == bestStatus && (score > best.score ||
				(score == best.score && s.Rel < best.sub.Rel)))
		if better {
			best = subMatch{sub: s, score: score, guess: status == stWeak}
			bestStatus = status
		}
	}
	return best
}

// scoreMatch rates one subtitle for one video.
func scoreMatch(v *Video, s *Subtitle, prefs map[string]bool) (int, int) {
	vm, sm := v.mi, s.mi
	score := 0
	keyOK, yearBad := false, false
	sep := string(filepath.Separator)

	if vm.HasEp {
		if sm.HasEp {
			if vm.Season != sm.Season || vm.Episode != sm.Episode {
				return 0, stRejected // wrong episode, never a match
			}
			keyOK = true
			score += 60
		} else {
			score -= 20
		}
	} else if sm.HasEp {
		score -= 20
	}

	ratio, jac := overlap(vm.Tokens, sm.Tokens)
	score += int((0.6*ratio + 0.4*jac) * 50)

	if vm.Year != 0 && sm.Year != 0 {
		if vm.Year == sm.Year {
			score += 15
		} else if !vm.HasEp {
			yearBad = true
			score -= 40
		}
	}

	sameDir := s.Dir == v.Dir
	switch {
	case sameDir:
		score += 12
	case strings.HasPrefix(s.Dir, v.Dir+sep) || strings.HasPrefix(v.Dir, s.Dir+sep):
		score += 6
	}

	switch {
	case sm.Lang != "" && prefs[sm.Lang]:
		score += 10
	case sm.Lang == "":
		score += 3
	}
	if strings.Contains(s.Name, ".a-default.") {
		score += 40 // the fetcher's chosen default beats its alternative
	}

	switch {
	case ratio >= 0.99 && jac >= 0.6 && !yearBad && (keyOK || !vm.HasEp):
		return score, stStrong
	case (keyOK && ratio > 0) || (ratio >= 0.5 && jac >= 0.25 && !yearBad):
		return score, stOK
	case ratio > 0 || sameDir || keyOK:
		return score, stWeak
	default:
		return 0, stRejected
	}
}

// videoLess sorts episodes by series, season and number; movies by title.
func videoLess(a, b *Video) bool {
	if a.Kind != b.Kind {
		return a.Kind == "episode"
	}
	if a.Kind == "episode" {
		if a.Group != b.Group {
			return strings.ToLower(a.Group) < strings.ToLower(b.Group)
		}
		if a.Season != b.Season {
			return a.Season < b.Season
		}
		if a.Episode != b.Episode {
			return a.Episode < b.Episode
		}
		return a.Name < b.Name
	}
	if a.Title != b.Title {
		return strings.ToLower(a.Title) < strings.ToLower(b.Title)
	}
	return a.Name < b.Name
}

func uniqStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func underAny(path string, dirs []string) bool {
	for _, d := range dirs {
		if path == d || strings.HasPrefix(path, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}




// stripFetchTag removes the part the downloader adds to its own file names
// (".a-default.subtitlecat.<id>", ".b-alt0.opensubtitles.<id>"), so only the video's name is analysed.
func stripFetchTag(base string) string {
	cut := len(base)
	for _, tag := range []string{".a-default.", ".b-alt", ".opensubtitles.", ".subtitlecat.", ".verified."} {
		if i := strings.Index(base, tag); i >= 0 && i < cut {
			cut = i
		}
	}
	return base[:cut]
}


func localIPv4s() []string {
	out := []string{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := n.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		out = append(out, ip.String())
	}
	return out
}

// handlePing lets the web page recognise this same server after its address changes.
// The id comes from the data folder, so it stays the same across restarts and differs
// between separate copies of the app. "ips" are the server's current addresses.
func (a *app) handlePing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, map[string]any{
		"app": "tvplayer",
		"id":  makeID(a.uploadDir),
		"ips": localIPv4s(),
	})
}


type Progress struct {
	T  float64 `json:"t"`
	D  float64 `json:"d"`
	At int64   `json:"at"`
}

// SubPrefs are the subtitle timing settings for one video.
type SubPrefs struct {
	Offset float64 `json:"offset"`
	Scale  float64 `json:"scale"`
	On     bool    `json:"on"`
}

// VideoState is everything remembered about one video.
type VideoState struct {
	Progress *Progress `json:"progress,omitempty"`
	SubPrefs *SubPrefs `json:"subPrefs,omitempty"`
	// Sub is "" for automatic, "none" for subtitles off, or a subtitle id.
	Sub string `json:"sub,omitempty"`
}

// StateStore keeps per-video state in one JSON file on disk.
type StateStore struct {
	mu     sync.Mutex
	path   string
	Videos map[string]*VideoState `json:"videos"`
}

// LoadStateStore reads the state file, or starts an empty one if it does not exist yet.
func LoadStateStore(path string) (*StateStore, error) {
	s := &StateStore{path: path, Videos: map[string]*VideoState{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("%s is damaged, move it aside and restart: %w", path, err)
	}
	if s.Videos == nil {
		s.Videos = map[string]*VideoState{}
	}
	return s, nil
}

// Get returns a copy of the state for one video.
func (s *StateStore) Get(id string) VideoState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vs := s.Videos[id]; vs != nil {
		return *vs
	}
	return VideoState{}
}

// update changes one video's state and saves the file. fn must assign new values,
// not modify the pointed-to structs in place.
func (s *StateStore) update(id string, fn func(*VideoState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs := s.Videos[id]
	if vs == nil {
		vs = &VideoState{}
		s.Videos[id] = vs
	}
	fn(vs)
	return s.saveLocked()
}

// Save writes the state file now.
func (s *StateStore) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

// saveLocked writes to a temporary file and renames it, so a crash never leaves a half-written file.
func (s *StateStore) saveLocked() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}




// One conversion at a time, so a small server is never overloaded.
var convertMu sync.Mutex

// cachePath is where the browser-friendly copy of a video is kept.
func (a *app) cachePath(id string) string {
	return filepath.Join(filepath.Dir(a.uploadDir), "cache", id+".mp4")
}

// handleConvert makes an H.264/AAC copy of a video that the browser cannot decode.
// It waits until the copy is ready, then answers ok.
func (a *app) handleConvert(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	out := a.cachePath(v.ID)

	convertMu.Lock()
	defer convertMu.Unlock()

	if _, err := os.Stat(out); err == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		writeError(w, http.StatusInternalServerError, "The cache folder could not be created.")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Hour)
	defer cancel()
	tmp := out + ".part"
	args := []string{"-y", "-v", "error", "-i", v.Path, "-map", "0:v:0", "-map", "0:a:0?"}
	codec, pix := probeVideo(v.Path)
	if codec == "h264" && (pix == "yuv420p" || pix == "yuvj420p") {
		// The picture is already fine for browsers: copy it and convert only the sound (fast).
		args = append(args, "-c:v", "copy")
	} else {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p")
	}
	args = append(args, "-c:a", "aac", "-b:a", "160k", "-ac", "2",
		"-movflags", "+faststart", "-f", "mp4", tmp)
	cmd := exec.CommandContext(ctx, findBin("ffmpeg"), args...)
	if msg, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(tmp)
		writeError(w, http.StatusInternalServerError,
			"Conversion failed. Is ffmpeg installed? "+err.Error()+" "+string(msg))
		return
	}
	if err := os.Rename(tmp, out); err != nil {
		writeError(w, http.StatusInternalServerError, "The converted file could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}



// probeVideo returns the codec and pixel format of the first video stream, or empty strings
// when ffprobe is not available.
func probeVideo(path string) (string, string) {
	bin := findBin("ffprobe")
	if !hasSlash(bin) {
		return "", ""
	}
	out, err := exec.Command(bin, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,pix_fmt", "-of", "csv=p=0", path).Output()
	if err != nil {
		return "", ""
	}
	parts := strings.Split(strings.TrimSpace(string(out)), ",")
	codec, pix := "", ""
	if len(parts) > 0 {
		codec = parts[0]
	}
	if len(parts) > 1 {
		pix = parts[1]
	}
	return codec, pix
}


type settingsAPI struct {
	store    *ConfigStore
	onChange func(Config)
}

// RegisterSettingsRoutes adds the settings and folder-browser endpoints to mux.
// onChange runs after every successful save, so the library can be rescanned.
func RegisterSettingsRoutes(mux *http.ServeMux, store *ConfigStore, onChange func(Config)) {
	api := &settingsAPI{store: store, onChange: onChange}
	mux.HandleFunc("GET /api/settings", api.get)
	mux.HandleFunc("PUT /api/settings", api.put)
	mux.HandleFunc("GET /api/fs", api.browse)
}

type settingsBody struct {
	VideoDirs         []string `json:"videoDirs"`
	SubtitleDirs      []string `json:"subtitleDirs"`
	PreferredLangs    []string `json:"preferredLangs"`
	SubtitleSize      int      `json:"subtitleSize"`
	RescanMinutes     int      `json:"rescanMinutes"`
	OpenSubtitlesKeys []string `json:"openSubtitlesKeys"`
}

func settingsFrom(c Config) settingsBody {
	return settingsBody{
		VideoDirs:         c.VideoDirs,
		SubtitleDirs:      c.SubtitleDirs,
		PreferredLangs:    c.PreferredLangs,
		SubtitleSize:      c.SubtitleSize,
		RescanMinutes:     c.RescanMinutes,
		OpenSubtitlesKeys: c.OpenSubtitlesKeys,
	}
}

func writeSettingsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSettingsError(w http.ResponseWriter, status int, msg string) {
	writeSettingsJSON(w, status, map[string]string{"error": msg})
}

func (a *settingsAPI) get(w http.ResponseWriter, r *http.Request) {
	writeSettingsJSON(w, http.StatusOK, settingsFrom(a.store.Get()))
}

func (a *settingsAPI) put(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var in settingsBody
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeSettingsError(w, http.StatusBadRequest, "The settings could not be read.")
		return
	}

	in.VideoDirs = cleanDirs(in.VideoDirs)
	in.SubtitleDirs = cleanDirs(in.SubtitleDirs)
	if err := validateDirs("Video folders", in.VideoDirs); err != nil {
		writeSettingsError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateDirs("Subtitle folders", in.SubtitleDirs); err != nil {
		writeSettingsError(w, http.StatusBadRequest, err.Error())
		return
	}

	next, err := a.store.Update(func(c *Config) {
		c.VideoDirs = in.VideoDirs
		c.SubtitleDirs = in.SubtitleDirs
		c.PreferredLangs = in.PreferredLangs
		c.SubtitleSize = in.SubtitleSize
		c.RescanMinutes = in.RescanMinutes
		c.OpenSubtitlesKeys = in.OpenSubtitlesKeys
	})
	if err != nil {
		writeSettingsError(w, http.StatusInternalServerError, "The settings could not be saved: "+err.Error())
		return
	}
	if a.onChange != nil {
		a.onChange(next)
	}
	writeSettingsJSON(w, http.StatusOK, settingsFrom(next))
}

type fsEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type fsListing struct {
	Path   string    `json:"path"`
	Parent string    `json:"parent"`
	Dirs   []fsEntry `json:"dirs"`
}

// browse lists sub-folders only. It never lists files.
// func (a *settingsAPI) browse(w http.ResponseWriter, r *http.Request) {
// 	p := r.URL.Query().Get("path")
// 	if p == "" {
// 		p = "/"
// 	}
// 	p = filepath.Clean(p)
// 	if !filepath.IsAbs(p) {
// 		writeSettingsError(w, http.StatusBadRequest, "Give a full path that starts with /.")
// 		return
// 	}

// 	real, err := filepath.EvalSymlinks(p)
// 	if err != nil {
// 		writeSettingsError(w, http.StatusNotFound, "That folder does not exist.")
// 		return
// 	}
// 	entries, err := os.ReadDir(real)
// 	if err != nil {
// 		writeSettingsError(w, http.StatusForbidden, "This folder cannot be opened. Check its permissions.")
// 		return
// 	}

// 	out := fsListing{Path: p, Parent: filepath.Dir(p), Dirs: []fsEntry{}}
// 	if p == "/" {
// 		out.Parent = ""
// 	}
// 	for _, e := range entries {
// 		name := e.Name()
// 		if strings.HasPrefix(name, ".") {
// 			continue
// 		}
// 		full := filepath.Join(p, name)
// 		isDir := e.IsDir()
// 		if !isDir && e.Type()&os.ModeSymlink != 0 {
// 			if fi, err := os.Stat(full); err == nil && fi.IsDir() {
// 				isDir = true
// 			}
// 		}
// 		if isDir {
// 			out.Dirs = append(out.Dirs, fsEntry{Name: name, Path: full})
// 		}
// 	}
// 	sort.Slice(out.Dirs, func(i, j int) bool {
// 		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
// 	})
// 	writeSettingsJSON(w, http.StatusOK, out)
// }


// browse lists sub-folders only. It never lists files.
// ?path= is the folder to open (empty means the home folder).
// ?hidden=1 also lists folders whose names start with a dot.
func (a *settingsAPI) browse(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" {
		// Start at the first folder that exists: the app's video folder, phone storage, home, then "/".
		cands := []string{os.Getenv("TVP_VIDEO_DIR"), "/storage/emulated/0", "/sdcard"}
		if h, err := os.UserHomeDir(); err == nil {
			cands = append(cands, h)
		}
		p = "/"
		for _, c := range cands {
			if c = strings.TrimSpace(c); c == "" {
				continue
			}
			if fi, err := os.Stat(c); err == nil && fi.IsDir() {
				p = c
				break
			}
		}
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		writeSettingsError(w, http.StatusBadRequest, "Give a full path that starts with /.")
		return
	}
	showHidden := r.URL.Query().Get("hidden") == "1"

	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		writeSettingsError(w, http.StatusNotFound, "That folder does not exist.")
		return
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		writeSettingsError(w, http.StatusForbidden, "This folder cannot be opened. Check its permissions.")
		return
	}

	out := fsListing{Path: p, Parent: filepath.Dir(p), Dirs: []fsEntry{}}
	if p == "/" {
		out.Parent = ""
	}
	for _, e := range entries {
		name := e.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(p, name)
		isDir := e.IsDir()
		if !isDir && e.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(full); err == nil && fi.IsDir() {
				isDir = true
			}
		}
		if isDir {
			out.Dirs = append(out.Dirs, fsEntry{Name: name, Path: full})
		}
	}
	sort.Slice(out.Dirs, func(i, j int) bool {
		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
	})
	writeSettingsJSON(w, http.StatusOK, out)
}



var binCache sync.Map

// findBin resolves a program name using os.Stat only. exec.LookPath uses the
// faccessat2 syscall, which Android's seccomp filter kills with SIGSYS.
// A path containing "/" makes exec skip LookPath entirely.
// Inside the Android app, programs are shipped as lib<name>.so in TVP_BIN_DIR.
func findBin(name string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		return name
	}
	if v, ok := binCache.Load(name); ok {
		return v.(string)
	}
	if dir := os.Getenv("TVP_BIN_DIR"); dir != "" {
		p := filepath.Join(dir, "lib"+name+".so")
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			binCache.Store(name, p)
			return p
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			binCache.Store(name, p)
			return p
		}
	}
	return name
}



//go:embed web
var webFS embed.FS

// app holds the live settings, the saved state, and the current library snapshot.
type app struct {
	store     *ConfigStore
	state     *StateStore
	uploadDir string
	subFetch  *subFetcher
	mb        *mbManager // MovieBox downloads (see mbdownload.go)

	snapMu sync.RWMutex
	snap   *snapshot

	buildMu  sync.Mutex
	rescanCh chan struct{}
}

func newApp(store *ConfigStore, state *StateStore, uploadDir string) *app {
	return &app{
		store:     store,
		state:     state,
		uploadDir: uploadDir,
		subFetch:  newSubFetcher(filepath.Dir(uploadDir)),
		mb:        newMBManager(filepath.Dir(uploadDir)),
		rescanCh:  make(chan struct{}, 1),
	}
}

func (a *app) current() *snapshot {
	a.snapMu.RLock()
	defer a.snapMu.RUnlock()
	return a.snap
}

// rebuild scans every folder and swaps in the new library. Only one rebuild runs at a time.
// The uploads folder is always included so uploaded subtitles are found.
func (a *app) rebuild() *snapshot {
	a.buildMu.Lock()
	defer a.buildMu.Unlock()
	cfg := a.store.Get()
	cfg.SubtitleDirs = append(cfg.SubtitleDirs, a.uploadDir)
	snap := buildLibrary(cfg)
	a.mb.inject(snap)   // downloaded movies are always in the library, wherever they were saved
	a.mb.decorate(snap) // real MovieBox titles for downloaded videos
	a.snapMu.Lock()
	a.snap = snap
	a.snapMu.Unlock()
	return snap
}

// requestRescan asks the rescan loop to rebuild now. Extra requests are merged into one.
func (a *app) requestRescan() {
	select {
	case a.rescanCh <- struct{}{}:
	default:
	}
}

// runRescanLoop rebuilds on the interval set in Settings, or sooner when settings change.
func (a *app) runRescanLoop(ctx context.Context) {
	for {
		minutes := a.store.Get().RescanMinutes
		if minutes > 2 {
			minutes = 2 // new files should appear within a couple of minutes
		}
		timer := time.NewTimer(time.Duration(minutes) * time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-a.rescanCh:
			timer.Stop()
		}
		a.rebuild()
		go a.fetchMissingSubtitles()
	}
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/library", a.handleLibrary)
	mux.HandleFunc("GET /api/subtitles", a.handleSubtitles)
	mux.HandleFunc("GET /api/video/{id}/stream", a.handleStream)
	mux.HandleFunc("POST /api/video/{id}/convert", a.handleConvert)
	mux.HandleFunc("GET /api/video/{id}/subtitle", a.handleCues)
	mux.HandleFunc("GET /api/video/{id}/subtitle-options", a.handleSubOptions)
	mux.HandleFunc("GET /api/video/{id}/subtitle-search", a.handleSubSearch)
	mux.HandleFunc("GET /api/video/{id}/subtitle-status", a.handleSubStatus)
	mux.HandleFunc("POST /api/video/{id}/subtitle/fetch", a.handleSubGet)
	mux.HandleFunc("POST /api/video/{id}/subtitle/refetch", a.handleSubRefetch)
	mux.HandleFunc("GET /api/video/{id}/subtitle.srt", a.handleSubSRT)
	mux.HandleFunc("GET /api/playlist.m3u", a.handlePlaylist)
	mux.HandleFunc("GET /api/subtitle-for", a.handleSubByPath)
	mux.HandleFunc("GET /api/subtitle-options-for", a.handleSubOptionsByPath)
	mux.HandleFunc("GET /api/progress-for", a.handleProgressByPath)
	mux.HandleFunc("GET /api/resume-for", a.handleResumeByPath)
	mux.HandleFunc("GET /api/video/{id}/thumb", a.handleThumb)
	mux.HandleFunc("PUT /api/video/{id}/subtitle", a.handleSetSub)
	mux.HandleFunc("POST /api/video/{id}/subtitle/upload", a.handleUpload)
	mux.HandleFunc("PUT /api/video/{id}/subprefs", a.handleSubPrefs)
	mux.HandleFunc("PUT /api/video/{id}/progress", a.handleProgress)
	mux.HandleFunc("POST /api/rescan", a.handleRescan)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /api/ping", a.handlePing)
	mux.HandleFunc("GET /api/subtitle-quota", a.handleSubQuota)
	a.registerFileRoutes(mux)
	a.registerMovieBoxRoutes(mux)

	// Settings API: /api/settings and /api/fs (defined in settings.go).
	RegisterSettingsRoutes(mux, a.store, func(Config) { a.requestRescan() })

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "settings.html")
	})
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "files.html")
	})
	mux.HandleFunc("GET /moviebox", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "moviebox.html")
	})
	mux.Handle("GET /", http.FileServerFS(sub))

	return secureHeaders(mux)
}

func (a *app) handleSubQuota(w http.ResponseWriter, r *http.Request) {
	keys := a.store.Get().OpenSubtitlesKeys
	writeJSON(w, http.StatusOK, map[string]any{"keys": a.subFetch.QuotaStatus(keys)})
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data:; media-src 'self'; connect-src 'self' http:; worker-src 'self'; "+
				"frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
