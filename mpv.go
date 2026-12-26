package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reStreamID = regexp.MustCompile(`/api/video/([0-9a-f]+)/stream`)

// srtTime formats seconds as 00:01:02,500.
func srtTime(t float64) string {
	if t < 0 {
		t = 0
	}
	ms := int64(t*1000 + 0.5)
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}




// handleSubByPath finds the library video for a local file path and serves its matched
// subtitle. mpv uses it when a file is opened directly, for example from the Files app.
func (a *app) handleSubByPath(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		http.Error(w, "The library is still loading.", http.StatusServiceUnavailable)
		return
	}
	found := findVideoByPath(snap, r.URL.Query().Get("path"))
	if found == nil {
		http.Error(w, "That file is not in the library.", http.StatusNotFound)
		return
	}
	r.SetPathValue("id", found.ID)
	a.handleSubSRT(w, r)
}

// findVideoByPath finds a library video from what mpv reports: a stream link, a full
// file path, or a file name that only one video has.
func findVideoByPath(snap *snapshot, rawPath string) *Video {
	if m := reStreamID.FindStringSubmatch(rawPath); m != nil {
		if v := snap.videoByID[m[1]]; v != nil {
			return v
		}
	}
	p := filepath.Clean(rawPath)
	for _, v := range snap.Videos {
		if v.Path == p {
			return v
		}
	}
	name := filepath.Base(p)
	var found *Video
	count := 0
	for _, v := range snap.Videos {
		if v.Name == name {
			found = v
			count++
		}
	}
	if count == 1 {
		return found
	}
	return nil
}

// handleSubOptionsByPath lists the downloaded subtitles for the video mpv is playing.
// It also starts a background fetch if the video has none yet.
func (a *app) handleSubOptionsByPath(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		http.Error(w, "The library is still loading.", http.StatusServiceUnavailable)
		return
	}
	found := findVideoByPath(snap, r.URL.Query().Get("path"))
	if found == nil {
		writeJSON(w, http.StatusOK, []subOption{})
		return
	}
	a.fetchOneNow(found)
	r.SetPathValue("id", found.ID)
	a.handleSubOptions(w, r)
}
// handleSubSRT serves the matched subtitle as a plain .srt file, with the saved
// delay and speed fix applied. mpv and VLC can load it straight from this address.
func (a *app) handleSubSRT(w http.ResponseWriter, r *http.Request) {
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	vs := a.state.Get(v.ID)
	sub, _ := chosenSub(snap, v, vs)
	explicit := false
	if id := r.URL.Query().Get("sub"); id != "" {
		if s := snap.subByID[id]; s != nil {
			explicit = sub == nil || sub.ID != id
			sub = subRefOf(s, false)
		}
	}
	if sub == nil || (!explicit && vs.SubPrefs != nil && !vs.SubPrefs.On) {
		http.Error(w, "No subtitle for this video.", http.StatusNotFound)
		return
	}
	cues, err := a.cuesFor(v, snap.subByID[sub.ID])
	if err != nil {
		http.Error(w, "This subtitle file could not be read.", http.StatusInternalServerError)
		return
	}
	offset, scale := 0.0, 1.0
	if vs.SubPrefs != nil && !explicit {
		offset, scale = vs.SubPrefs.Offset, vs.SubPrefs.Scale
	}
	var b strings.Builder
	n := 0
	for _, c := range cues {
		s, e := c.S*scale+offset, c.E*scale+offset
		if e <= 0 {
			continue
		}
		n++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", n, srtTime(s), srtTime(e), c.T)
	}
	w.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

// handleProgressByPath lets mpv report playback position for a video opened by local file
// path, the same way handleSubByPath finds the video. mpv calls this on a timer and when
// the file ends, so progress survives mpv quitting or the device powering off.
func (a *app) handleProgressByPath(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		http.Error(w, "The library is still loading.", http.StatusServiceUnavailable)
		return
	}
	rawPath := r.URL.Query().Get("path")
	var found *Video
	if m := reStreamID.FindStringSubmatch(rawPath); m != nil {
		found = snap.videoByID[m[1]]
	}
	if found == nil {
		p := filepath.Clean(rawPath)
		for _, v := range snap.Videos {
			if v.Path == p {
				found = v
				break
			}
		}
	}
	if found == nil {
		name := filepath.Base(rawPath)
		count := 0
		for _, v := range snap.Videos {
			if v.Name == name {
				found = v
				count++
			}
		}
		if count != 1 {
			found = nil
		}
	}
	if found == nil {
		http.Error(w, "That file is not in the library.", http.StatusNotFound)
		return
	}
	t, terr := strconv.ParseFloat(r.URL.Query().Get("t"), 64)
	d, derr := strconv.ParseFloat(r.URL.Query().Get("d"), 64)
	if terr != nil || derr != nil || !(d > 0) || !(t >= 0) {
		http.Error(w, "The position is not valid.", http.StatusBadRequest)
		return
	}
	if t > d {
		t = d
	}
	prog := &Progress{T: t, D: d, At: time.Now().Unix()}
	if err := a.state.update(found.ID, func(vs *VideoState) { vs.Progress = prog }); err != nil {
		http.Error(w, "The position could not be saved.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("ok"))
}

// handleResumeByPath lets mpv ask where a video last left off before it starts playing,
// found the same way handleProgressByPath finds it when saving a position.
func (a *app) handleResumeByPath(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		http.Error(w, "The library is still loading.", http.StatusServiceUnavailable)
		return
	}
	rawPath := r.URL.Query().Get("path")
	var found *Video
	if m := reStreamID.FindStringSubmatch(rawPath); m != nil {
		found = snap.videoByID[m[1]]
	}
	if found == nil {
		p := filepath.Clean(rawPath)
		for _, v := range snap.Videos {
			if v.Path == p {
				found = v
				break
			}
		}
	}
	if found == nil {
		name := filepath.Base(rawPath)
		count := 0
		for _, v := range snap.Videos {
			if v.Name == name {
				found = v
				count++
			}
		}
		if count != 1 {
			found = nil
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if found == nil {
		_, _ = w.Write([]byte(`{"found":false}`))
		return
	}
	vs := a.state.Get(found.ID)
	if vs.Progress == nil {
		_, _ = w.Write([]byte(`{"found":false}`))
		return
	}
	fmt.Fprintf(w, `{"found":true,"t":%.3f,"d":%.3f}`, vs.Progress.T, vs.Progress.D)
}

// handlePlaylist returns the library as a playlist for mpv or VLC.
// Add ?q=fringe to list only videos whose name contains that word.
// Each entry that was started before gets ?t=SECONDS so the player can resume it.
func (a *app) handlePlaylist(w http.ResponseWriter, r *http.Request) {
	snap := a.current()
	if snap == nil {
		http.Error(w, "The library is still loading.", http.StatusServiceUnavailable)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	base := "http://" + r.Host
	// ?from=ID starts the playlist at that video and keeps going through the same series.
	var start *Video
	if id := r.URL.Query().Get("from"); id != "" {
		start = snap.videoByID[id]
	}
	started := start == nil
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, v := range snap.Videos {
		if !started {
			if v.ID != start.ID {
				continue
			}
			started = true
		} else if start != nil && (v.Kind != start.Kind || v.Group != start.Group) {
			break
		}
		label := v.Title
		if v.Kind == "episode" {
			label = v.Group + " " + v.Title
		}
		label = strings.ReplaceAll(strings.ReplaceAll(label, "\n", " "), "\r", " ")
		if q != "" && !strings.Contains(strings.ToLower(label+" "+v.Name), q) {
			continue
		}
		suffix := ""
		if p := a.state.Get(v.ID).Progress; p != nil && p.D > 0 && p.T > 5 && p.T < p.D-20 {
			suffix = fmt.Sprintf("?t=%.1f", p.T)
		}
		fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s/api/video/%s/stream%s\n", label, base, v.ID, suffix)
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}
