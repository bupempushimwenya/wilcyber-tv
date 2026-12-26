package main

import (
	"bytes"
	"net"
	"encoding/binary"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const biliSite = "https://www.bilibili.tv"
const biliUA = "Mozilla/5.0 (Linux; Android 16; Pixel 10) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36"

type biliItem struct {
	AID      string  `json:"aid"`
	Title    string  `json:"title"`
	Duration string  `json:"duration"`
	Secs     int     `json:"secs"`
	Views    string  `json:"views"`
	Author   string  `json:"author"`
	viewsN   float64
}

var (
	reBiliLi     = regexp.MustCompile(`(?s)<li class="section__list__item".*?</li>`)
	reBiliAid    = regexp.MustCompile(`href="[^"]*?/video/(\d+)`)
	reBiliTitle  = regexp.MustCompile(`(?s)<p class="highlights".*?</p>`)
	reBiliDur    = regexp.MustCompile(`bstar-video-card__cover-mask-text[^>]*>([^<]+)<`)
	reBiliAuthor = regexp.MustCompile(`bstar-video-card__nickname[^>]*><span>([^<]*)<`)
	reBiliViews  = regexp.MustCompile(`(?s)<p class="bstar-video-card__desc[^>]*>(.*?)</p>`)
)

func biliSecs(d string) int {
	secs := 0
	for _, p := range strings.Split(strings.TrimSpace(d), ":") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0
		}
		secs = secs*60 + n
	}
	return secs
}

func biliViewsNum(v string) float64 {
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "Views"))
	mult := 1.0
	switch {
	case strings.HasSuffix(v, "K"):
		mult, v = 1e3, strings.TrimSuffix(v, "K")
	case strings.HasSuffix(v, "M"):
		mult, v = 1e6, strings.TrimSuffix(v, "M")
	}
	f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
	return f * mult
}

func biliSearch(query string) ([]biliItem, error) {
	req, err := http.NewRequest("GET", biliSite+"/en/search-result?q="+url.QueryEscape(query), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", biliUA) // no Accept-Encoding header: Go then decompresses for us
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("bilibili search failed (%d)", resp.StatusCode)
	}
	page, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var out []biliItem
	for _, li := range reBiliLi.FindAllString(string(page), -1) {
		am := reBiliAid.FindStringSubmatch(li)
		if am == nil {
			continue
		}
		it := biliItem{AID: am[1], Duration: "", Author: "Unknown"}
		if t := reBiliTitle.FindString(li); t != "" {
			it.Title = strings.TrimSpace(html.UnescapeString(reHTMLTag.ReplaceAllString(t, "")))
		}
		if m := reBiliDur.FindStringSubmatch(li); m != nil {
			it.Duration = strings.TrimSpace(m[1])
			it.Secs = biliSecs(it.Duration)
		}
		if m := reBiliAuthor.FindStringSubmatch(li); m != nil {
			it.Author = html.UnescapeString(strings.TrimSpace(m[1]))
		}
		if m := reBiliViews.FindStringSubmatch(li); m != nil {
			it.Views = strings.Trim(strings.TrimSpace(reHTMLTag.ReplaceAllString(m[1], "")), "· ")
			it.viewsN = biliViewsNum(it.Views)
		}
		if it.Title != "" {
			out = append(out, it)
		}
	}
	return out, nil
}

// ---------- resolving a video natively (no yt-dlp, works inside the APK) ----------

type biliInfo struct {
	URL      string // a single muxed file, only set when audio is not separate
	VideoURL string
	AudioURL string
	Height   int
	Subs     map[string]string // language -> subtitle file url
	Quals    []biliQual        // every resolution on offer, best first
	fetched  time.Time
}

type biliQual struct {
	Height int
	URL    string
	avc    bool
}

// pick returns a copy of info that plays the given height (0 or unknown = the default best).
func (i *biliInfo) pick(h int) *biliInfo {
	if h <= 0 {
		return i
	}
	for _, q := range i.Quals {
		if q.Height == h {
			c := *i
			c.VideoURL, c.Height = q.URL, q.Height
			if c.AudioURL == "" {
				c.URL = q.URL
			}
			return &c
		}
	}
	return i
}

var (
	biliMu    sync.Mutex
	biliCache = map[string]*biliInfo{}
)

func biliGetJSON(u string, out any) error {
	var lastErr error
	// Try 0 looks like yt-dlp (no Referer, no Origin). Try 1 looks like the website.
	for try := 0; try < 2; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("User-Agent", biliUA)
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		if try == 1 {
			req.Header.Set("Referer", biliSite+"/")
			req.Header.Set("Origin", biliSite)
			req.Header.Set("Cookie", "bstar-web-lang=en; buvid3="+fmt.Sprintf("%x", time.Now().UnixNano())+"infoc")
		}
		resp, err := biliClient.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		cancel()
		head := strings.TrimSpace(string(b))
		if len(head) > 120 {
			head = head[:120]
		}
		if resp.StatusCode != 200 {
			lastErr = fmt.Errorf("bilibili answered %d: %s", resp.StatusCode, head)
			continue
		}
		if err := json.Unmarshal(b, out); err != nil {
			lastErr = fmt.Errorf("bilibili sent an unreadable answer: %s", head)
			continue
		}
		return nil
	}
	return lastErr
}

func biliResolve(aid string, fresh bool) (*biliInfo, error) {
	biliMu.Lock()
	if c, ok := biliCache[aid]; ok && !fresh && time.Since(c.fetched) < 4*time.Minute {
		biliMu.Unlock()
		return c, nil
	}
	biliMu.Unlock()

	var pj struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Playurl struct {
				Video []struct {
					VideoResource struct {
						URL       string   `json:"url"`
						BackupURL []string `json:"backup_url"`
						Height    int      `json:"height"`
						Width     any      `json:"width"`
						Codecs    string   `json:"codecs"`
					} `json:"video_resource"`
					StreamInfo struct {
						Quality   int `json:"quality"`
						DescWords any `json:"desc_words"`
					} `json:"stream_info"`
				} `json:"video"`
				AudioResource []struct {
					URL       string   `json:"url"`
					BackupURL []string `json:"backup_url"`
					Quality   int      `json:"quality"`
				} `json:"audio_resource"`
			} `json:"playurl"`
		} `json:"data"`
	}
	u := "https://api.bilibili.tv/intl/gateway/web/playurl?s_locale=en_US&platform=web&aid=" + url.QueryEscape(aid)
	err := biliGetJSON(u, &pj)
	if err != nil || pj.Code != 0 || len(pj.Data.Playurl.Video) == 0 {
		err = biliGetJSON(u+"&qn=64&type=0&device=wap&tf=0&spm_id=bstar-web.ugc-video-detail.0.0&from_spm_id=", &pj)
	}
	if err != nil {
		return nil, errors.New("bilibili lookup failed: " + err.Error())
	}
	if pj.Code != 0 {
		return nil, fmt.Errorf("bilibili lookup failed: %s (code %d)", pj.Message, pj.Code)
	}
	info := &biliInfo{Subs: map[string]string{}, fetched: time.Now()}
	bestQ := -1
	for _, v := range pj.Data.Playurl.Video {
		vu := v.VideoResource.URL
		if vu == "" && len(v.VideoResource.BackupURL) > 0 {
			vu = v.VideoResource.BackupURL[0]
		}
		if vu == "" {
			continue
		}
		tier := biliTier(fmt.Sprint(v.StreamInfo.DescWords), biliNum(v.VideoResource.Width), v.VideoResource.Height)
		biliLog("bilibili tier: desc=%v w=%v h=%d q=%d -> %dp", v.StreamInfo.DescWords, v.VideoResource.Width, v.VideoResource.Height, v.StreamInfo.Quality, tier)
		q := v.StreamInfo.Quality*10 + tier/100
		isAvc := strings.HasPrefix(strings.ToLower(v.VideoResource.Codecs), "avc")
		if isAvc {
			q += 1000 // H.264 plays everywhere, prefer it
		}
		if h := tier; h > 0 {
			found := false
			for k := range info.Quals {
				if info.Quals[k].Height == h {
					found = true
					if isAvc && !info.Quals[k].avc {
						info.Quals[k] = biliQual{h, vu, true}
					}
				}
			}
			if !found {
				info.Quals = append(info.Quals, biliQual{h, vu, isAvc})
			}
		}
		if q > bestQ {
			bestQ = q
			info.VideoURL, info.Height = vu, tier
		}
	}
	sort.Slice(info.Quals, func(a, b int) bool { return info.Quals[a].Height > info.Quals[b].Height })
	bestA := -1
	for _, a := range pj.Data.Playurl.AudioResource {
		au := a.URL
		if au == "" && len(a.BackupURL) > 0 {
			au = a.BackupURL[0]
		}
		if au != "" && a.Quality > bestA {
			bestA = a.Quality
			info.AudioURL = au
		}
	}
	if info.VideoURL == "" {
		return nil, errors.New("bilibili returned no playable video for this item")
	}
	if info.AudioURL == "" {
		info.URL = info.VideoURL // already one file
	}

	// Subtitles are optional: any failure here is ignored.
	var sj struct {
		Data struct {
			VideoSubtitle []struct {
				LangKey string `json:"lang_key"`
				URL     string `json:"url"`
			} `json:"video_subtitle"`
		} `json:"data"`
	}
	su := "https://api.bilibili.tv/intl/gateway/web/v2/subtitle?s_locale=en_US&platform=web&episode_id=0&aid=" + url.QueryEscape(aid)
	if biliGetJSON(su, &sj) == nil {
		for _, s := range sj.Data.VideoSubtitle {
			if s.URL != "" && s.LangKey != "" {
				info.Subs[s.LangKey] = s.URL
			}
		}
	}
	biliMu.Lock()
	biliCache[aid] = info
	biliMu.Unlock()
	return info, nil
}

// biliCues reads a Bilibili subtitle: its own JSON format, or normal SRT/VTT/ASS.
func biliCues(b []byte) []subCue {
	t := decodeText(b)
	if s := strings.TrimSpace(t); strings.HasPrefix(s, "{") {
		var j struct {
			Body []struct {
				From    float64 `json:"from"`
				To      float64 `json:"to"`
				Content string  `json:"content"`
			} `json:"body"`
		}
		if json.Unmarshal([]byte(s), &j) == nil {
			var out []subCue
			for _, c := range j.Body {
				if txt := strings.TrimSpace(c.Content); txt != "" {
					out = append(out, subCue{S: c.From, E: c.To, T: txt})
				}
			}
			return out
		}
	}
	return parseSubtitle(t)
}

func biliPickLang(info *biliInfo, lan string) string {
	if u, ok := info.Subs[lan]; ok && lan != "" {
		return u
	}
	keys := make([]string, 0, len(info.Subs))
	for k := range info.Subs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.HasPrefix(strings.ToLower(k), "en") {
			return info.Subs[k]
		}
	}
	if lan == "" && len(keys) > 0 {
		return info.Subs[keys[0]]
	}
	return ""
}

// ---------- handlers ----------

func handleBiliSearch(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	year, _ := strconv.Atoi(r.URL.Query().Get("year"))
	if title == "" {
		writeJSON(w, 200, map[string]any{"items": []biliItem{}})
		return
	}
	all, err := biliSearch(title)
	if err != nil {
		log.Println("bilibili search:", err)
		httpErr(w, 502, err.Error())
		return
	}
	tw := words(title)
	sig := 0
	for _, w := range tw {
		if len(w) >= 3 {
			sig++
		}
	}
	type ranked struct {
		it    biliItem
		score int
	}
	var list []ranked
	for _, it := range all {
		if it.Secs < 3000 { // full movies only
			continue
		}
		mi := analyze(it.Title)
		set := map[string]bool{}
		for _, x := range words(it.Title) {
			set[x] = true
		}
		hits := 0
		for _, x := range tw {
			if len(x) >= 3 && set[x] {
				hits++
			}
		}
		// related: at least half of the significant title words are present
		if sig > 0 && hits*2 < sig {
			continue
		}
		score := hits * 5
		if strings.Join(words(mi.Title), " ") == strings.Join(tw, " ") {
			score += 100 // exact title
		}
		if titleMatches(tw, it.Title) {
			score += 50
		}
		if year != 0 && mi.Year == year {
			score += 20
		} else if year != 0 && mi.Year != 0 {
			score -= 30
		}
		list = append(list, ranked{it, score})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].it.viewsN > list[j].it.viewsN
	})
	out := []biliItem{}
	for i, x := range list {
		if i >= 10 {
			break
		}
		out = append(out, x.it)
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func handleBiliInfo(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("aid")
	if aid == "" {
		httpErr(w, 400, "aid required")
		return
	}
	info, err := biliResolve(aid, false)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	type c struct {
		Lan  string `json:"lan"`
		Name string `json:"name"`
	}
	caps := []c{}
	for lan := range info.Subs {
		caps = append(caps, c{lan, lan})
	}
	sort.Slice(caps, func(i, j int) bool {
		ei, ej := strings.HasPrefix(caps[i].Lan, "en"), strings.HasPrefix(caps[j].Lan, "en")
		if ei != ej {
			return ei
		}
		return caps[i].Lan < caps[j].Lan
	})
	heights := []int{}
	for _, q := range info.Quals {
		heights = append(heights, q.Height)
	}
	writeJSON(w, 200, map[string]any{"captions": caps, "height": info.Height, "qualities": heights, "streamable": info.VideoURL != ""})
}

func handleBiliStreamOld(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("aid")
	if aid == "" {
		httpErr(w, 400, "aid required")
		return
	}
	for attempt := 0; attempt < 2; attempt++ {
		info, err := biliResolve(aid, attempt == 1)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		if info.URL == "" {
			httpErr(w, 404, "This Bilibili video has no single-file stream. Use Download instead.")
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), "GET", info.URL, nil)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		req.Header.Set("User-Agent", biliUA)
		req.Header.Set("Referer", biliSite+"/")
		req.Header.Set("Accept-Encoding", "identity")
		if rg := r.Header.Get("Range"); rg != "" {
			req.Header.Set("Range", rg)
		}
		resp, err := mediaClient.Do(req)
		if err != nil {
			httpErr(w, 502, "upstream error: "+err.Error())
			return
		}
		if resp.StatusCode == 403 || resp.StatusCode == 410 {
			resp.Body.Close()
			continue
		}
		h := w.Header()
		for _, k := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
			if v := resp.Header.Get(k); v != "" {
				h.Set(k, v)
			}
		}
		if h.Get("Accept-Ranges") == "" {
			h.Set("Accept-Ranges", "bytes")
		}
		h.Set("Content-Type", "video/mp4")
		if r.URL.Query().Get("dl") == "1" {
			name := safeName(r.URL.Query().Get("title"))
			if name == "" {
				name = "video"
			}
			h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.mp4"`, name))
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
		resp.Body.Close()
		return
	}
	httpErr(w, 502, "The Bilibili link expired and refreshing failed.")
}

func handleBiliSub(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	aid := qv.Get("aid")
	info, err := biliResolve(aid, false)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	su := biliPickLang(info, qv.Get("lan"))
	if su == "" {
		httpErr(w, 404, "subtitle not found")
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "GET", su, nil)
	req.Header.Set("User-Agent", biliUA)
	req.Header.Set("Referer", biliSite+"/")
	resp, err := httpc.Do(req)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	cues := biliCues(b)
	if len(cues) == 0 {
		httpErr(w, 404, "subtitle has no readable lines")
		return
	}
	var sb strings.Builder
	if qv.Get("raw") == "1" {
		for i, c := range cues {
			fmt.Fprintf(&sb, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
		}
		name := safeName(qv.Get("title"))
		if name == "" {
			name = "subtitle"
		}
		w.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.srt"`, name))
		w.Write([]byte(sb.String()))
		return
	}
	sb.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		fmt.Fprintf(&sb, "%s --> %s\n%s\n\n", strings.Replace(srtTime(c.S), ",", ".", 1),
			strings.Replace(srtTime(c.E), ",", ".", 1), c.T)
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Write([]byte(sb.String()))
}

// ---------- saving to the library (called from mbRun) ----------

// biliFetch downloads Bilibili's video and audio with the app's own ffmpeg (no yt-dlp),
// joins them into one .mp4, and saves an English subtitle next to it.
func (a *app) biliFetchOld(ctx context.Context, job *mbJob) (string, error) {
	m := a.mb
	final := mbDest(job.root, job.mbReq, ".mp4")
	if err := os.MkdirAll(filepath.Dir(final), 0o750); err != nil {
		return "", errors.New(friendlyWriteErr(err))
	}
	m.mu.Lock()
	job.Final = final
	m.saveJobsLocked()
	m.mu.Unlock()
	if fi, err := os.Stat(final); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		return final, nil
	}
	bin := findBin("ffmpeg")
	if !hasSlash(bin) {
		return "", errors.New("ffmpeg is not available on the server")
	}

	var info *biliInfo
	var err error
	for try := 0; try < 3; try++ {
		info, err = biliResolve(job.Bili, true)
		if err == nil {
			break
		}
		if !mbSleep(ctx, 3*time.Second) {
			return "", ctx.Err()
		}
	}
	if err != nil {
		return "", err
	}

	part := final + ".part"
	_ = os.Remove(part)
	hdr := "Referer: " + biliSite + "/\r\nUser-Agent: " + biliUA + "\r\n"
	args := []string{"-y", "-v", "error", "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "10"}
	args = append(args, "-headers", hdr, "-i", info.VideoURL)
	if info.AudioURL != "" {
		args = append(args, "-headers", hdr, "-i", info.AudioURL, "-map", "0:v:0", "-map", "1:a:0")
	}
	args = append(args, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", part)

	cmd := exec.CommandContext(ctx, bin, args...)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return "", err
	}
	finished := make(chan struct{})
	go func() {
		t := time.NewTicker(700 * time.Millisecond)
		defer t.Stop()
		var last int64
		lastT := time.Now()
		for {
			select {
			case <-finished:
				return
			case <-t.C:
				fi, e := os.Stat(part)
				if e != nil {
					continue
				}
				now := time.Now()
				sp := float64(fi.Size()-last) / now.Sub(lastT).Seconds()
				last, lastT = fi.Size(), now
				size := fi.Size()
				m.update(job, func(j *mbJob) {
					if !j.paused {
						j.State = "downloading"
					}
					j.Done, j.Total, j.Speed, j.Error = size, 0, sp, ""
				})
			}
		}
	}()
	werr := cmd.Wait()
	close(finished)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if werr != nil {
		_ = os.Remove(part)
		msg := strings.TrimSpace(errBuf.String())
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		return "", errors.New("ffmpeg failed: " + msg)
	}
	if err := os.Rename(part, final); err != nil {
		return "", errors.New(friendlyWriteErr(err))
	}

	// English subtitle next to the video (optional).
	base := strings.TrimSuffix(final, ".mp4")
	for lan, su := range info.Subs {
		if !strings.HasPrefix(strings.ToLower(lan), "en") {
			continue
		}
		req, e := http.NewRequestWithContext(ctx, "GET", su, nil)
		if e != nil {
			continue
		}
		req.Header.Set("User-Agent", biliUA)
		req.Header.Set("Referer", biliSite+"/")
		resp, e := httpc.Do(req)
		if e != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		cues := biliCues(b)
		if len(cues) == 0 {
			continue
		}
		var sb strings.Builder
		for i, c := range cues {
			fmt.Fprintf(&sb, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
		}
		_ = os.WriteFile(base+".en.srt", []byte(sb.String()), 0o660)
		break
	}
	return final, nil
}

// biliHasSubs is true when yt-dlp saved a subtitle file next to the video.
func biliHasSubs(video string) bool {
	base := strings.TrimSuffix(video, filepath.Ext(video))
	for _, pat := range []string{base + ".*.srt", base + ".*.vtt"} {
		if m, _ := filepath.Glob(pat); len(m) > 0 {
			return true
		}
	}
	return false
}


// All Bilibili traffic (playurl API and CDN files) leaves over IPv4 only. The CDN links are
// signed for the caller's IPv4 address ("oi=" in the link); if the API call and the file
// download leave over different IP families, the CDN answers 403.
var biliClient = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		return d.DialContext(ctx, "tcp4", addr)
	},
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	IdleConnTimeout:       60 * time.Second,
}}

func biliLog(f string, a ...any) { log.Printf(f, a...) }

func biliHost(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return u
}



// Bilibili serves video and audio as two separate fragmented MP4 files. bili_mux.go joins
// them into ONE virtual MP4 (no ffmpeg, no yt-dlp). It is used for playing in the page and
// for saving to the library.

var errBiliExpired = errors.New("the Bilibili link expired or was refused")

func biliMin(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// Header sets tried in order. yt-dlp (which works for you) sends a desktop Chrome user agent
// and a Bilibili Referer, so that is one of the sets.
const biliDesktopUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/92.0.4515.115 Safari/537.36"

var biliProfiles = []struct{ ua, ref string }{
	{biliDesktopUA, biliSite + "/"},
	{biliUA, biliSite + "/"},
	{biliDesktopUA, ""},
	{biliUA, ""},
}

 

func biliTotalOf(resp *http.Response) int64 {
	if cr := resp.Header.Get("Content-Range"); strings.Contains(cr, "/") {
		if n, e := strconv.ParseInt(cr[strings.LastIndex(cr, "/")+1:], 10, 64); e == nil {
			return n
		}
	}
	if resp.StatusCode == 200 && resp.ContentLength > 0 {
		return resp.ContentLength
	}
	return -1
}

func biliReadRange(ctx context.Context, u string, start, end int64) ([]byte, error) {
	resp, err := biliGet(ctx, u, start, end)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, end-start+1))
}



type biliBox struct {
	typ              string
	start, hdr, end  int
}

func biliChildren(b []byte) ([]biliBox, error) {
	var out []biliBox
	pos := 0
	for pos+8 <= len(b) {
		size := int(binary.BigEndian.Uint32(b[pos : pos+4]))
		typ := string(b[pos+4 : pos+8])
		if size == 1 {
			return nil, errors.New("unsupported box size")
		}
		if size == 0 {
			size = len(b) - pos
		}
		if size < 8 || pos+size > len(b) {
			return nil, errors.New("damaged Bilibili file header")
		}
		out = append(out, biliBox{typ, pos, 8, pos + size})
		pos += size
	}
	return out, nil
}


// biliDropChild returns trak (a whole box) without its child box called name.
func biliDropChild(trak []byte, name string) ([]byte, error) {
	kids, err := biliChildren(trak[8:])
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, trak[:8]...)
	for _, k := range kids {
		if k.typ == name {
			continue
		}
		out = append(out, trak[8+k.start:8+k.end]...)
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

func biliSetTrackID(trak []byte, id uint32) {
	kids, _ := biliChildren(trak[8:])
	for _, k := range kids {
		if k.typ != "tkhd" {
			continue
		}
		body := trak[8+k.start+k.hdr : 8+k.end]
		off := 12
		if len(body) > 0 && body[0] == 1 {
			off = 20
		}
		if len(body) >= off+4 {
			binary.BigEndian.PutUint32(body[off:off+4], id)
		}
	}
}







// biliLazy sends the response headers only when the first byte is written,
// so a refused link can still be retried with a fresh one.
type biliLazy struct {
	w       http.ResponseWriter
	status  int
	started bool
}

func (l *biliLazy) Write(p []byte) (int, error) {
	if !l.started {
		l.started = true
		l.w.WriteHeader(l.status)
	}
	return l.w.Write(p)
}

func handleBiliStream(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("aid")
	if aid == "" {
		httpErr(w, 400, "aid required")
		return
	}
	ctx := r.Context()
	for attempt := 0; attempt < 2; attempt++ {
		info, err := biliResolve(aid, attempt == 1)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		wantH, _ := strconv.Atoi(r.URL.Query().Get("h"))
		info = info.pick(wantH)
		lay, err := biliGetLayout(ctx, info)
		if err != nil {
			if errors.Is(err, errBiliExpired) && attempt == 0 {
				continue
			}
			httpErr(w, 502, "Bilibili: "+err.Error())
			return
		}
		start, end, status := int64(0), lay.total-1, 200
		if rg := r.Header.Get("Range"); strings.HasPrefix(rg, "bytes=") {
			spec := strings.TrimPrefix(rg, "bytes=")
			if i := strings.IndexByte(spec, ','); i >= 0 {
				spec = spec[:i]
			}
			from, to, _ := strings.Cut(spec, "-")
			ok := true
			if from == "" {
				n, e := strconv.ParseInt(to, 10, 64)
				ok = e == nil && n > 0
				if ok {
					start = lay.total - n
					if start < 0 {
						start = 0
					}
				}
			} else {
				n, e := strconv.ParseInt(from, 10, 64)
				ok = e == nil && n >= 0
				start = n
				if ok && to != "" {
					m, e2 := strconv.ParseInt(to, 10, 64)
					if e2 != nil || m < n {
						ok = false
					} else if m < end {
						end = m
					}
				}
			}
			if !ok || start >= lay.total {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", lay.total))
				httpErr(w, 416, "range not satisfiable")
				return
			}
			status = 206
		}
		h := w.Header()
		h.Set("Content-Type", "video/mp4")
		h.Set("Accept-Ranges", "bytes")
		h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		if status == 206 {
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, lay.total))
		}
		if r.URL.Query().Get("dl") == "1" {
			name := safeName(r.URL.Query().Get("title"))
			if name == "" {
				name = "video"
			}
			h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.mp4"`, name))
		}
		lw := &biliLazy{w: w, status: status}
		err = biliCopy(ctx, lw, info, lay, start, end)
		if err == nil || lw.started {
			return // finished, or the browser/connection ended mid-way
		}
		if errors.Is(err, errBiliExpired) && attempt == 0 {
			continue
		}
		httpErr(w, 502, "Bilibili: "+err.Error())
		return
	}
	httpErr(w, 502, "The Bilibili link was refused and refreshing it failed.")
}

// ---------- saving to the library (called from mbRun) ----------

type biliProgress struct {
	f     *os.File
	m     *mbManager
	job   *mbJob
	total int64
	done  int64
	lastB int64
	last  time.Time
	stall *time.Timer
}

func (p *biliProgress) Write(b []byte) (int, error) {
	n, err := p.f.Write(b)
	p.done += int64(n)
	p.stall.Reset(45 * time.Second)
	if now := time.Now(); now.Sub(p.last) >= 500*time.Millisecond {
		sp := float64(p.done-p.lastB) / now.Sub(p.last).Seconds()
		p.last, p.lastB = now, p.done
		d := p.done
		p.m.update(p.job, func(j *mbJob) {
			if !j.paused {
				j.State = "downloading"
			}
			j.Done, j.Total, j.Speed, j.Error = d, p.total, sp, ""
		})
	}
	return n, err
}

// biliSave writes the joined file into part, continuing from whatever is already there.
func (a *app) biliSave(ctx context.Context, job *mbJob, info *biliInfo, lay *biliLayout, part string) error {
	var have int64
	if fi, e := os.Stat(part); e == nil {
		have = fi.Size()
	}
	if have > lay.total {
		_ = os.Remove(part)
		have = 0
	}
	if have == lay.total {
		return nil
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o660)
	if err != nil {
		return errors.New(friendlyWriteErr(err))
	}
	defer f.Close()
	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return err
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(45*time.Second, cancel) // no data for 45 s: drop and retry
	defer stall.Stop()
	m := a.mb
	pw := &biliProgress{f: f, m: m, job: job, total: lay.total, done: have, lastB: have, last: time.Now(), stall: stall}
	m.update(job, func(j *mbJob) {
		if !j.paused {
			j.State = "downloading"
		}
		j.Done, j.Total, j.Error = have, lay.total, ""
	})
	return biliCopy(cctx, pw, info, lay, have, lay.total-1)
}

func biliSaveSub(ctx context.Context, info *biliInfo, final string) {
	base := strings.TrimSuffix(final, ".mp4")
	for lan, su := range info.Subs {
		if !strings.HasPrefix(strings.ToLower(lan), "en") {
			continue
		}
		req, e := http.NewRequestWithContext(ctx, "GET", su, nil)
		if e != nil {
			continue
		}
		req.Header.Set("User-Agent", biliUA)
		req.Header.Set("Referer", biliSite+"/")
		resp, e := httpc.Do(req)
		if e != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		cues := biliCues(b)
		if len(cues) == 0 {
			continue
		}
		var sb strings.Builder
		for i, c := range cues {
			fmt.Fprintf(&sb, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
		}
		_ = os.WriteFile(base+".en.srt", []byte(sb.String()), 0o660)
		break
	}
}

// biliFetch saves the joined Bilibili file to the library. No ffmpeg, no yt-dlp.
func (a *app) biliFetch(ctx context.Context, job *mbJob) (string, error) {
	m := a.mb
	final := mbDest(job.root, job.mbReq, ".mp4")
	if err := os.MkdirAll(filepath.Dir(final), 0o750); err != nil {
		return "", errors.New(friendlyWriteErr(err))
	}
	m.mu.Lock()
	job.Final = final
	m.saveJobsLocked()
	m.mu.Unlock()
	if fi, err := os.Stat(final); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		return final, nil
	}

	part := final + ".part"
	var info *biliInfo
	failures := 0
	fresh := true
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var lay *biliLayout
		var err error
		info, err = biliResolve(job.Bili, fresh)
		if err == nil {
			info = info.pick(job.Res) // the quality chosen before downloading
			lay, err = biliGetLayout(ctx, info)
		}
		if err == nil {
			err = a.biliSave(ctx, job, info, lay, part)
		}
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		failures++
		fresh = true
		if failures > 8 {
			return "", err
		}
		why := err.Error()
		m.update(job, func(j *mbJob) {
			if !j.paused {
				j.State = "waiting"
			}
			j.Error = "Connection problem, retrying: " + why
			j.Speed = 0
		})
		if !mbSleep(ctx, time.Duration(failures)*2*time.Second) {
			return "", ctx.Err()
		}
	}
	if err := os.Rename(part, final); err != nil {
		return "", errors.New(friendlyWriteErr(err))
	}
	biliSaveSub(ctx, info, final)
	return final, nil
}



// biliGet asks the CDN for a byte range. end < 0 means "to the end of the file".
func biliGet(ctx context.Context, u string, start, end int64) (*http.Response, error) {
	lastCode := 0
	for i, pf := range biliProfiles {
		t0 := time.Now()
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", pf.ua)
		if pf.ref != "" {
			req.Header.Set("Referer", pf.ref)
		}
		req.Header.Set("Accept-Encoding", "identity")
		if end >= 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		} else {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}
		resp, err := biliClient.Do(req)
		if err != nil {
			biliLog("bilibili cdn: %s bytes=%d-%d failed after %v: %v", biliHost(u), start, end, time.Since(t0).Round(time.Millisecond), err)
			return nil, err
		}
		biliLog("bilibili cdn: %s bytes=%d-%d set %d -> %d in %v", biliHost(u), start, end, i, resp.StatusCode, time.Since(t0).Round(time.Millisecond))
		if resp.StatusCode == 403 || resp.StatusCode == 410 {
			lastCode = resp.StatusCode
			resp.Body.Close()
			continue
		}
		if resp.StatusCode == 200 && start > 0 {
			resp.Body.Close()
			return nil, errors.New("the Bilibili server ignored a range request")
		}
		if resp.StatusCode != 200 && resp.StatusCode != 206 {
			code := resp.StatusCode
			resp.Body.Close()
			return nil, fmt.Errorf("the Bilibili server answered %d", code)
		}
		return resp, nil
	}
	return nil, fmt.Errorf("%w (CDN answered %d)", errBiliExpired, lastCode)
}

// biliNum turns a JSON number of unknown type into an int.
func biliNum(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

var biliTierRe = regexp.MustCompile(`(?i)(\d{3,4})\s*p`)

// biliTier turns what Bilibili reports into a normal quality name (240, 360, 480, 720, 1080...).
// Wide films are letterboxed, so their real height (like 536) is NOT the quality name.
// Order: the tier name Bilibili gives, then the video width, then the height rounded.
func biliTier(desc string, width, height int) int {
	if m := biliTierRe.FindStringSubmatch(desc); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 0 {
			return n
		}
	}
	if strings.Contains(strings.ToLower(desc), "4k") {
		return 2160
	}
	byWidth := []struct{ w, h int }{{256, 144}, {428, 240}, {644, 360}, {858, 480}, {1288, 720}, {1920, 1080}, {2560, 1440}, {3840, 2160}}
	for _, t := range byWidth {
		if width > 0 && width >= t.w*92/100 && width <= t.w*108/100 {
			return t.h
		}
	}
	best, bd := height, 1<<30
	for _, t := range []int{144, 240, 360, 480, 720, 1080, 1440, 2160} {
		d := height - t
		if d < 0 {
			d = -d
		}
		if d < bd {
			best, bd = t, d
		}
	}
	return best
}



type biliSrcFrag struct{ off, size, dur int64 }

// biliProbe is what we learn from the first bytes of one Bilibili file.
type biliProbe struct {
	ftyp, moov []byte
	timescale  uint32
	earliest   uint64
	frags      []biliSrcFrag
	total      int64
}

type biliFrag struct {
	audio bool
	src   int64 // offset inside Bilibili's own file
	size  int64
	out   int64 // offset inside the joined file
}

type biliLayout struct {
	head    []byte // ftyp + moov + sidx
	frags   []biliFrag
	total   int64 // size of the joined file
	single  bool  // Bilibili sent one file with sound already inside: pass it through
	patchAt int64 // where the track number sits inside an audio fragment
	aNew    uint32
}

func bmU32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }
func bmU64(b []byte) uint64 { return binary.BigEndian.Uint64(b) }

// biliFetchPrefix reads the first n bytes of a file and its total size.
func biliFetchPrefix(ctx context.Context, u string, n int64) ([]byte, int64, error) {
	resp, err := biliGet(ctx, u, 0, n-1)
	if err != nil {
		return nil, -1, err
	}
	defer resp.Body.Close()
	total := biliTotalOf(resp)
	b, err := io.ReadAll(io.LimitReader(resp.Body, n))
	if len(b) == 0 && err != nil {
		return nil, total, err
	}
	return b, total, nil
}

// biliParseHead reads the top-level boxes in buf. It returns the probe when it has
// everything, or need > 0 when buf must be larger.
func biliParseHead(buf []byte, total int64) (*biliProbe, int64, error) {
	p := &biliProbe{total: total}
	var sidx []byte
	var sidxEnd int64
	pos := int64(0)
	have := int64(len(buf))
	for {
		if pos+8 > have {
			if have >= total {
				break
			}
			return nil, have * 2, nil
		}
		size := int64(bmU32(buf[pos:]))
		typ := string(buf[pos+4 : pos+8])
		hdr := int64(8)
		if size == 1 {
			if pos+16 > have {
				return nil, pos + 16, nil
			}
			size = int64(bmU64(buf[pos+8:]))
			hdr = 16
		} else if size == 0 {
			size = total - pos
		}
		if size < hdr {
			return nil, 0, errors.New("damaged Bilibili file header")
		}
		if typ == "moof" || typ == "mdat" {
			break
		}
		if pos+size > have {
			return nil, pos + size, nil
		}
		if hdr == 8 {
			box := append([]byte{}, buf[pos:pos+size]...)
			switch typ {
			case "ftyp":
				p.ftyp = box
			case "moov":
				p.moov = box
			case "sidx":
				if sidx == nil {
					sidx, sidxEnd = box, pos+size
				}
			}
		}
		pos += size
	}
	if p.moov == nil {
		return nil, 0, errors.New("this Bilibili file has no header (moov)")
	}
	if sidx == nil {
		return nil, 0, errors.New("this Bilibili file has no seek index (sidx), so it cannot be joined")
	}
	if err := biliParseSidx(p, sidx, sidxEnd); err != nil {
		return nil, 0, err
	}
	return p, 0, nil
}

func biliParseSidx(p *biliProbe, box []byte, end int64) error {
	b := box[8:]
	if len(b) < 24 {
		return errors.New("damaged Bilibili index")
	}
	ver := b[0]
	p.timescale = bmU32(b[8:])
	var first uint64
	off := 0
	if ver == 0 {
		p.earliest = uint64(bmU32(b[12:]))
		first = uint64(bmU32(b[16:]))
		off = 20
	} else {
		if len(b) < 32 {
			return errors.New("damaged Bilibili index")
		}
		p.earliest = bmU64(b[12:])
		first = bmU64(b[20:])
		off = 28
	}
	off += 2 // reserved
	count := int(binary.BigEndian.Uint16(b[off:]))
	off += 2
	if p.timescale == 0 || off+count*12 > len(b) {
		return errors.New("damaged Bilibili index")
	}
	at := end + int64(first)
	for i := 0; i < count; i++ {
		e := b[off+i*12:]
		w := bmU32(e)
		if w&0x80000000 != 0 {
			return errors.New("this Bilibili file has a nested index and cannot be joined")
		}
		size := int64(w & 0x7FFFFFFF)
		dur := int64(bmU32(e[4:]))
		if at+size > p.total {
			size = p.total - at
		}
		if size <= 0 {
			break
		}
		p.frags = append(p.frags, biliSrcFrag{off: at, size: size, dur: dur})
		at += size
	}
	if len(p.frags) == 0 {
		return errors.New("this Bilibili file has no media fragments")
	}
	return nil
}

func biliProbeFile(ctx context.Context, u string) (*biliProbe, error) {
	want := int64(256 << 10)
	for try := 0; try < 6; try++ {
		buf, total, err := biliFetchPrefix(ctx, u, want)
		if err != nil {
			return nil, err
		}
		if total <= 0 {
			return nil, errors.New("could not read the Bilibili file size")
		}
		p, need, err := biliParseHead(buf, total)
		if err != nil {
			return nil, err
		}
		if p != nil {
			return p, nil
		}
		if need <= want {
			need = want * 2
		}
		if need > 64<<20 {
			return nil, errors.New("this Bilibili file has an unusually large header")
		}
		want = need
	}
	return nil, errors.New("could not read the Bilibili file header")
}

func biliTrakID(trak []byte) uint32 {
	kids, _ := biliChildren(trak[8:])
	for _, k := range kids {
		if k.typ != "tkhd" {
			continue
		}
		body := trak[8+k.start+k.hdr : 8+k.end]
		off := 12
		if len(body) > 0 && body[0] == 1 {
			off = 20
		}
		if len(body) >= off+4 {
			return bmU32(body[off:])
		}
	}
	return 0
}

// biliAudioPatchAt reads the first audio fragment's moof and returns where the track
// number sits inside a fragment. It also checks the fragment is safe to renumber.
func biliAudioPatchAt(ctx context.Context, u string, a *biliProbe, origID uint32) (int64, error) {
	f := a.frags[0]
	n := biliMin(f.size, 8192)
	resp, err := biliGet(ctx, u, f.off, f.off+n-1)
	if err != nil {
		return 0, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, n))
	resp.Body.Close()
	if len(b) < 16 || string(b[4:8]) != "moof" {
		return 0, errors.New("unsupported Bilibili audio fragment")
	}
	ms := int64(bmU32(b))
	if ms < 16 || ms > int64(len(b)) {
		return 0, errors.New("unsupported Bilibili audio fragment size")
	}
	kids, err := biliChildren(b[8:ms])
	if err != nil {
		return 0, err
	}
	for _, k := range kids {
		if k.typ != "traf" {
			continue
		}
		inner, err := biliChildren(b[8+k.start+8 : 8+k.end])
		if err != nil {
			return 0, err
		}
		for _, t := range inner {
			if t.typ != "tfhd" {
				continue
			}
			pos := int64(8 + k.start + 8 + t.start)
			flags := bmU32(b[pos+8:]) & 0xFFFFFF
			if flags&0x1 != 0 {
				return 0, errors.New("this Bilibili audio uses absolute offsets and cannot be joined")
			}
			at := pos + 12
			if at+4 > int64(len(b)) || bmU32(b[at:]) != origID {
				return 0, errors.New("unexpected Bilibili audio track number")
			}
			return at, nil
		}
	}
	return 0, errors.New("no track header in the Bilibili audio fragment")
}

func biliPutMvhd(piece []byte, nextID uint32, durSec float64) {
	body := piece[8:]
	tsOff, durOff, nextOff := 12, 16, 96
	if len(body) > 0 && body[0] == 1 {
		tsOff, durOff, nextOff = 20, 24, 108
	}
	if len(body) < nextOff+4 {
		return
	}
	ts := bmU32(body[tsOff:])
	dur := uint64(durSec*float64(ts) + 0.5)
	if body[0] == 1 {
		binary.BigEndian.PutUint64(body[durOff:], dur)
	} else {
		if dur > 0xFFFFFFFF {
			dur = 0xFFFFFFFF
		}
		binary.BigEndian.PutUint32(body[durOff:], uint32(dur))
	}
	binary.BigEndian.PutUint32(body[nextOff:], nextID)
}

func biliMovieTimescale(piece []byte) uint32 {
	body := piece[8:]
	off := 12
	if len(body) > 0 && body[0] == 1 {
		off = 20
	}
	if len(body) < off+4 {
		return 0
	}
	return bmU32(body[off:])
}

// biliMvex copies the video's mvex, fixes its total length and adds the audio trex.
func biliMvex(piece, audioTrex []byte, movieTS uint32, durSec float64) ([]byte, error) {
	kids, err := biliChildren(piece[8:])
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, piece[:8]...)
	for _, k := range kids {
		c := append([]byte{}, piece[8+k.start:8+k.end]...)
		if k.typ == "mehd" && len(c) >= 16 {
			dur := uint64(durSec*float64(movieTS) + 0.5)
			if c[8] == 1 && len(c) >= 20 {
				binary.BigEndian.PutUint64(c[12:], dur)
			} else {
				binary.BigEndian.PutUint32(c[12:], uint32(dur))
			}
		}
		out = append(out, c...)
	}
	out = append(out, audioTrex...)
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

func biliBuild(v, a *biliProbe, patchAt int64) (*biliLayout, error) {
	vk, err := biliChildren(v.moov[8:])
	if err != nil {
		return nil, err
	}
	ak, err := biliChildren(a.moov[8:])
	if err != nil {
		return nil, err
	}
	var audioTrak, audioTrex []byte
	for _, k := range ak {
		switch k.typ {
		case "trak":
			if audioTrak == nil {
				audioTrak = append([]byte{}, a.moov[8+k.start:8+k.end]...)
			}
		case "mvex":
			inner, err := biliChildren(a.moov[8+k.start+8 : 8+k.end])
			if err != nil {
				return nil, err
			}
			for _, t := range inner {
				if t.typ == "trex" && audioTrex == nil {
					audioTrex = append([]byte{}, a.moov[8+k.start+8+t.start:8+k.start+8+t.end]...)
				}
			}
		}
	}
	if audioTrak == nil || audioTrex == nil || len(audioTrex) < 16 {
		return nil, errors.New("no usable audio track found in the Bilibili audio file")
	}
	audioID := biliTrakID(audioTrak)
	audioTrak, err = biliDropChild(audioTrak, "edts") // its time base differs from the video file's
	if err != nil {
		return nil, err
	}

	var videoID, movieTS uint32
	haveMvex := false
	for _, k := range vk {
		switch k.typ {
		case "trak":
			if videoID == 0 {
				videoID = biliTrakID(v.moov[8+k.start : 8+k.end])
			}
		case "mvhd":
			movieTS = biliMovieTimescale(v.moov[8+k.start : 8+k.end])
		case "mvex":
			haveMvex = true
		}
	}
	if videoID == 0 || !haveMvex {
		return nil, errors.New("this Bilibili video file cannot be joined")
	}
	newID := audioID
	if newID == videoID || newID == 0 {
		newID = videoID + 1
	}
	biliSetTrackID(audioTrak, newID)
	binary.BigEndian.PutUint32(audioTrex[12:16], newID)

	// Timeline of each file, in seconds.
	vStart := make([]float64, len(v.frags))
	t := float64(v.earliest)
	for i, f := range v.frags {
		vStart[i] = t / float64(v.timescale)
		t += float64(f.dur)
	}
	durSec := (t - float64(v.earliest)) / float64(v.timescale)
	at := float64(a.earliest)
	aStart := make([]float64, len(a.frags))
	for i, f := range a.frags {
		aStart[i] = at / float64(a.timescale)
		at += float64(f.dur)
	}
	if ad := (at - float64(a.earliest)) / float64(a.timescale); ad > durSec {
		durSec = ad
	}

	// New moov: the video's, plus the audio track and its trex.
	var payload []byte
	inserted := false
	for _, k := range vk {
		piece := append([]byte{}, v.moov[8+k.start:8+k.end]...)
		switch k.typ {
		case "mvhd":
			biliPutMvhd(piece, newID+1, durSec)
		case "mvex":
			if !inserted {
				payload = append(payload, audioTrak...)
				inserted = true
			}
			piece, err = biliMvex(piece, audioTrex, movieTS, durSec)
			if err != nil {
				return nil, err
			}
		}
		payload = append(payload, piece...)
	}
	moov := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(moov[0:4], uint32(8+len(payload)))
	copy(moov[4:8], "moov")
	moov = append(moov, payload...)

	ftyp := v.ftyp
	if ftyp == nil {
		ftyp = []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', '5', 0, 0, 2, 0, 'i', 's', 'o', '5', 'm', 'p', '4', '1'}
	}

	// Group: one video fragment followed by the audio fragments that start before the next one.
	type group struct {
		v biliSrcFrag
		a []biliSrcFrag
	}
	groups := make([]group, len(v.frags))
	for i := range v.frags {
		groups[i].v = v.frags[i]
	}
	for j, af := range a.frags {
		gi := sort.Search(len(vStart), func(i int) bool { return vStart[i] > aStart[j]+1e-6 }) - 1
		if gi < 0 {
			gi = 0
		}
		groups[gi].a = append(groups[gi].a, af)
	}

	sidxVer := byte(0)
	if v.earliest > 0xFFFFFFFF {
		sidxVer = 1
	}
	sidxLen := 8 + 4 + 4 + 4 + 8 + 2 + 2 + 12*len(groups)
	if sidxVer == 1 {
		sidxLen += 8
	}
	headLen := int64(len(ftyp) + len(moov) + sidxLen)

	sidx := make([]byte, 0, sidxLen)
	sidx = binary.BigEndian.AppendUint32(sidx, uint32(sidxLen))
	sidx = append(sidx, "sidx"...)
	sidx = append(sidx, sidxVer, 0, 0, 0)
	sidx = binary.BigEndian.AppendUint32(sidx, videoID)
	sidx = binary.BigEndian.AppendUint32(sidx, v.timescale)
	if sidxVer == 1 {
		sidx = binary.BigEndian.AppendUint64(sidx, v.earliest)
		sidx = binary.BigEndian.AppendUint64(sidx, 0)
	} else {
		sidx = binary.BigEndian.AppendUint32(sidx, uint32(v.earliest))
		sidx = binary.BigEndian.AppendUint32(sidx, 0)
	}
	sidx = binary.BigEndian.AppendUint16(sidx, 0)
	sidx = binary.BigEndian.AppendUint16(sidx, uint16(len(groups)))
	if len(groups) > 0xFFFF {
		return nil, errors.New("this Bilibili video has too many fragments to join")
	}

	lay := &biliLayout{patchAt: patchAt, aNew: newID}
	out := headLen
	for _, g := range groups {
		gStart := out
		lay.frags = append(lay.frags, biliFrag{audio: false, src: g.v.off, size: g.v.size, out: out})
		out += g.v.size
		for _, af := range g.a {
			lay.frags = append(lay.frags, biliFrag{audio: true, src: af.off, size: af.size, out: out})
			out += af.size
		}
		if out-gStart > 0x7FFFFFFF {
			return nil, errors.New("a Bilibili fragment is too large to join")
		}
		sidx = binary.BigEndian.AppendUint32(sidx, uint32(out-gStart))
		sidx = binary.BigEndian.AppendUint32(sidx, uint32(g.v.dur))
		sidx = binary.BigEndian.AppendUint32(sidx, 0x90000000) // starts with a keyframe
	}
	lay.total = out

	head := make([]byte, 0, headLen)
	head = append(head, ftyp...)
	head = append(head, moov...)
	head = append(head, sidx...)
	if int64(len(head)) != headLen {
		return nil, fmt.Errorf("internal error: header is %d bytes, expected %d", len(head), headLen)
	}
	lay.head = head
	return lay, nil
}

var (
	biliLayMu    sync.Mutex
	biliLayCache = map[string]*biliLayout{}
)

func biliPathOf(u string) string {
	for i := 0; i < len(u); i++ {
		if u[i] == '?' {
			return biliHost(u) + u[:i]
		}
	}
	return u
}

// biliGetLayout returns the joined-file layout (cached: it does not change between link refreshes).
func biliGetLayout(ctx context.Context, info *biliInfo) (*biliLayout, error) {
	key := biliPathOf(info.VideoURL) + "|" + biliPathOf(info.AudioURL)
	biliLayMu.Lock()
	if l, ok := biliLayCache[key]; ok {
		biliLayMu.Unlock()
		return l, nil
	}
	biliLayMu.Unlock()

	var l *biliLayout
	if info.AudioURL == "" { // one file, sound already inside: serve it as it is
		resp, err := biliGet(ctx, info.VideoURL, 0, 0)
		if err != nil {
			return nil, err
		}
		total := biliTotalOf(resp)
		resp.Body.Close()
		if total <= 0 {
			return nil, errors.New("could not read the Bilibili file size")
		}
		l = &biliLayout{single: true, total: total}
	} else {
		v, err := biliProbeFile(ctx, info.VideoURL)
		if err != nil {
			return nil, err
		}
		a, err := biliProbeFile(ctx, info.AudioURL)
		if err != nil {
			return nil, err
		}
		ak, _ := biliChildren(a.moov[8:])
		var origID uint32
		for _, k := range ak {
			if k.typ == "trak" {
				origID = biliTrakID(a.moov[8+k.start : 8+k.end])
				break
			}
		}
		patchAt, err := biliAudioPatchAt(ctx, info.AudioURL, a, origID)
		if err != nil {
			return nil, err
		}
		l, err = biliBuild(v, a, patchAt)
		if err != nil {
			return nil, err
		}
	}
	biliLayMu.Lock()
	biliLayCache[key] = l
	biliLayMu.Unlock()
	return l, nil
}

// ---------- reading the joined file ----------

// biliWriteErr marks an error from the reader of our output (player closed), not from Bilibili.
type biliWriteErr struct{ err error }

func (e biliWriteErr) Error() string { return e.err.Error() }
func (e biliWriteErr) Unwrap() error { return e.err }

// biliStream is ONE long connection to a Bilibili file that is read forward. Video and audio
// each keep their own, so a whole movie costs two requests instead of thousands.
type biliStream struct {
	url    string
	body   io.ReadCloser
	cancel context.CancelFunc
	cur    int64
	buf    []byte
}

func (s *biliStream) close() {
	if s.body != nil {
		s.body.Close()
		s.body = nil
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

func (s *biliStream) open(ctx context.Context, off int64) error {
	s.close()
	cctx, cancel := context.WithCancel(ctx)
	resp, err := biliGet(cctx, s.url, off, -1)
	if err != nil {
		cancel()
		return err
	}
	s.body, s.cancel, s.cur = resp.Body, cancel, off
	return nil
}

// copyN copies n bytes starting at source offset off. A dropped connection is reopened
// where it stopped; a connection that sends nothing for 30 s is dropped the same way.
func (s *biliStream) copyN(ctx context.Context, w io.Writer, off, n int64, fix func([]byte, int64)) error {
	if s.buf == nil {
		s.buf = make([]byte, 64<<10)
	}
	retries := 0
	var done int64
	for n > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.body == nil || s.cur != off {
			if err := s.open(ctx, off); err != nil {
				return err
			}
		}
		want := int64(len(s.buf))
		if n < want {
			want = n
		}
		idle := time.AfterFunc(30*time.Second, s.cancel)
		k, err := s.body.Read(s.buf[:want])
		idle.Stop()
		if k > 0 {
			chunk := s.buf[:k]
			if fix != nil {
				fix(chunk, done)
			}
			if _, werr := w.Write(chunk); werr != nil {
				return biliWriteErr{werr}
			}
			off += int64(k)
			s.cur += int64(k)
			n -= int64(k)
			done += int64(k)
			retries = 0
		}
		if err != nil && n > 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.close()
			retries++
			if retries > 3 {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return err
			}
		}
	}
	return nil
}

func (l *biliLayout) fixAudio(chunk []byte, rel int64) {
	if rel >= l.patchAt+4 || rel+int64(len(chunk)) <= l.patchAt {
		return
	}
	var nb [4]byte
	binary.BigEndian.PutUint32(nb[:], l.aNew)
	for i := int64(0); i < 4; i++ {
		if p := l.patchAt + i - rel; p >= 0 && p < int64(len(chunk)) {
			chunk[p] = nb[i]
		}
	}
}

// biliCopy writes bytes start..end (inclusive) of the joined file to w.
func biliCopy(ctx context.Context, w io.Writer, info *biliInfo, l *biliLayout, start, end int64) error {
	if l.single {
		s := &biliStream{url: info.VideoURL}
		defer s.close()
		return s.copyN(ctx, w, start, end-start+1, nil)
	}
	pos := start
	if hl := int64(len(l.head)); pos < hl {
		stop := biliMin(end, hl-1)
		if _, err := w.Write(l.head[pos : stop+1]); err != nil {
			return biliWriteErr{err}
		}
		pos = stop + 1
	}
	if pos > end {
		return nil
	}
	vs := &biliStream{url: info.VideoURL}
	as := &biliStream{url: info.AudioURL}
	defer vs.close()
	defer as.close()
	i := sort.Search(len(l.frags), func(i int) bool { return l.frags[i].out+l.frags[i].size > pos })
	for pos <= end && i < len(l.frags) {
		f := l.frags[i]
		in := pos - f.out
		n := biliMin(f.size-in, end-pos+1)
		s := vs
		var fix func([]byte, int64)
		if f.audio {
			s = as
			base := in
			fix = func(chunk []byte, done int64) { l.fixAudio(chunk, base+done) }
		}
		if err := s.copyN(ctx, w, f.src+in, n, fix); err != nil {
			return err
		}
		pos += n
		if in+n == f.size {
			i++
		}
	}
	if pos <= end {
		return io.ErrUnexpectedEOF
	}
	return nil
}
