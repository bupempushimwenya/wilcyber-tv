package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// At most two thumbnails are made at the same time, so a big library never overloads the server.
var thumbSem = make(chan struct{}, 2)
var thumbLocks sync.Map
var thumbFailed sync.Map // id -> time of the last failure; retried after thumbRetryAfter

const thumbRetryAfter = 2 * time.Minute

const thumbPlaceholder = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 480 270"><rect width="480" height="270" fill="#1d2330"/><circle cx="240" cy="135" r="38" fill="#2f3a52"/><path d="M228 114v42l36-21z" fill="#8fa3c8"/></svg>`

func (a *app) thumbPath(id string) string {
	return filepath.Join(filepath.Dir(a.uploadDir), "cache", "thumbs", id+".jpg")
}

func hasSlash(s string) bool { return strings.ContainsRune(s, filepath.Separator) }

func videoDuration(path string) float64 {
	if bin := findBin("ffprobe"); hasSlash(bin) {
		out, err := exec.Command(bin, "-v", "error", "-show_entries", "format=duration",
			"-of", "csv=p=0", path).Output()
		if err == nil {
			if d, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64); d > 0 {
				return d
			}
		}
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v", ".mov", ".3gp":
		return mp4Duration(path) // no ffprobe: read the length from the MP4 header
	}
	return 0
}

func runFFmpeg(args []string) error {
	bin := findBin("ffmpeg")
	if !hasSlash(bin) {
		return errors.New("ffmpeg was not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if n := findBin("nice"); hasSlash(n) {
		cmd = exec.CommandContext(ctx, n, append([]string{"-n", "10", bin}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, msg)
	}
	return nil
}

// makeThumbFile saves one small JPEG. Videos are tried at about 12% in (to skip opening
// logos), then at 1 second, then at the very start, so short or odd files still work.
func (a *app) makeThumbFile(id, path string, image bool) error {
	out := a.thumbPath(id)
	lk, _ := thumbLocks.LoadOrStore(id, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	if fileExists(out) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return err
	}
	seeks := []string{""}
	if !image {
		at := videoDuration(path) * 0.12
		if at < 1 {
			at = 1
		}
		if at > 300 {
			at = 300
		}
		seeks = []string{fmt.Sprintf("%.1f", at), "1.0", "0"}
	}
	tmp := strings.TrimSuffix(out, ".jpg") + ".part.jpg"
	var lastErr error
	tried := map[string]bool{}
	for _, s := range seeks {
		if tried[s] {
			continue
		}
		tried[s] = true
		args := []string{"-y", "-v", "error"}
		if !image {
			args = append(args, "-ss", s)
		}
		args = append(args, "-i", path, "-frames:v", "1", "-vf", "scale=480:-2", "-q:v", "5", tmp)
		if err := runFFmpeg(args); err != nil {
			lastErr = err
			_ = os.Remove(tmp)
			continue
		}
		if fi, err := os.Stat(tmp); err != nil || fi.Size() == 0 {
			lastErr = errors.New("ffmpeg made an empty picture")
			_ = os.Remove(tmp)
			continue
		}
		return os.Rename(tmp, out)
	}
	return lastErr
}

func (a *app) makeThumb(v *Video) error {
	return a.makeThumbFile(v.ID, v.Path, false)
}

// serveThumb sends the thumbnail, making it first if needed. For videos it never answers
// 404: a placeholder picture is sent instead, and the real thumbnail is retried later.
func (a *app) serveThumb(w http.ResponseWriter, r *http.Request, id, path string, image bool) {
	fail := func() {
		if image {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(thumbPlaceholder))
	}
	out := a.thumbPath(id)
	if !fileExists(out) {
		if t, bad := thumbFailed.Load(id); bad && time.Since(t.(time.Time)) < thumbRetryAfter {
			fail()
			return
		}
		select {
		case thumbSem <- struct{}{}:
			defer func() { <-thumbSem }()
		case <-r.Context().Done():
			return
		}
		if !image {
			a.onlineCover(id, path) // a real cover for movies that are not from MovieBox
		}
		if err := a.makeThumbFile(id, path, image); err != nil {
			log.Printf("thumbnail %s: %v", filepath.Base(path), err)
			thumbFailed.Store(id, time.Now())
			fail()
			return
		}
		thumbFailed.Delete(id)
	}
	f, err := os.Open(out)
	if err != nil {
		fail()
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		fail()
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, "thumb.jpg", fi.ModTime(), f)
}

func (a *app) handleThumb(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	a.serveThumb(w, r, v.ID, v.Path, false)
}