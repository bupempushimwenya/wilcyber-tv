// MovieBox: search, browse, play and download. This is part of the TV Player server now;
// every MovieBox endpoint lives under /api/mb/ (see registerMovieBoxRoutes at the bottom).
package main

import (
	"encoding/binary"
	"unicode"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	searchAPI  = "https://h5-api.aoneroom.com/wefeed-h5api-bff"
	dlAPI      = "https://mzfi.me/wefeed-h5api-bff"
	playAPI    = "https://movieboxhd.net/wefeed-h5api-bff"
	siteOrigin = "https://movieboxhd.net"
	userAgent  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36"
)

// ====================== token handling ======================

var (
	tokMu sync.Mutex
	token string
)

func tokenFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".moviebox_token")
}

func clean(t string) string {
	t = strings.TrimSpace(t)
	t = strings.Trim(t, `"`)
	return strings.ReplaceAll(t, "%22", "")
}

func jwtExp(tok string) int64 {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return 0
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var p struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(b, &p) != nil {
		return 0
	}
	return int64(p.Exp)
}

func valid(tok string, margin int64) bool {
	return tok != "" && jwtExp(tok)-time.Now().Unix() > margin
}

func fetchGuestToken() string {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	type try struct {
		u string
		q url.Values
	}
	tries := []try{
		{dlAPI + "/subject/download", url.Values{
			"subjectId": {"4191963760367656968"}, "se": {"0"}, "ep": {"0"},
			"detailPath": {"avengers-endgame-suQ7hMMeFZ4"}}},
		{dlAPI + "/country-code", nil},
		{"https://mzfi.me/", nil},
		{"https://movieboxhd.net/", nil},
	}
	for _, t := range tries {
		u := t.u
		if len(t.q) > 0 {
			u += "?" + t.q.Encode()
		}
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", siteOrigin)
		req.Header.Set("Referer", siteOrigin+"/")
		req.Header.Set("x-client-info", `{"timezone":"Africa/Lusaka"}`)
		req.Header.Set("x-request-lang", "en")
		req.Header.Set("x-no-high-risk-restrict", "0")
		resp, err := c.Do(req)
		if err != nil {
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		tok := ""
		if xu := resp.Header.Get("x-user"); xu != "" {
			var p struct {
				Token string `json:"token"`
			}
			if json.Unmarshal([]byte(xu), &p) == nil {
				tok = p.Token
			}
		}
		if tok == "" {
			for _, ck := range jar.Cookies(req.URL) {
				switch ck.Name {
				case "token", "mb_token", "mb_guest_token":
					if ck.Value != "" && tok == "" {
						tok = clean(ck.Value)
					}
				}
			}
		}
		if valid(tok, 0) {
			return tok
		}
	}
	return ""
}

func saveToken(t string) {
	if err := os.WriteFile(tokenFile(), []byte(t), 0o600); err != nil {
		log.Println("could not save token:", err)
	}
}

func getToken(force bool) (string, error) {
	tokMu.Lock()
	defer tokMu.Unlock()
	if !force {
		if valid(token, 86400) {
			return token, nil
		}
		if env := clean(os.Getenv("MB_TOKEN")); valid(env, 86400) {
			token = env
			return token, nil
		}
		if b, err := os.ReadFile(tokenFile()); err == nil {
			if c := strings.TrimSpace(string(b)); valid(c, 86400) {
				token = c
				return token, nil
			}
		}
	}
	tok := fetchGuestToken()
	if tok == "" {
		return "", errors.New("could not get a guest token automatically; paste the 'mb_token' cookie via the Token button")
	}
	token = tok
	saveToken(tok)
	return token, nil
}

// ====================== API layer ======================

var httpc = &http.Client{Timeout: 20 * time.Second}

func setHdrs(req *http.Request, referer, origin, tok string) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", referer)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Cookie", "mb_token=%22"+tok+"%22; i18n_lang=en")
	req.Header.Set("x-client-info", `{"timezone":"Africa/Lusaka"}`)
	req.Header.Set("x-request-lang", "en")
	req.Header.Set("x-no-high-risk-restrict", "0")
	req.Header.Set("x-vip-restrict", "0")
	req.Header.Set("x-u-aid", "08f546ee-2902-4d5a-8e4a-f8bf615e4fdf")
	// MovieBox now checks these two. The trailing character is a NON-BREAKING SPACE (U+00A0),
	// copied from the website. Without it the play API only returns a 23-second ad clip.
	req.Header.Set("x-fetc-url", "h5sec\u00a0")
	req.Header.Set("x-fetch-thief", "everyday\u00a0")
	req.Header["x-source"] = []string{""}
	req.Header.Set("sec-ch-ua", `"Google Chrome";v="159", "Not/A)Brand";v="8", "Chromium";v="159"`)
	req.Header.Set("sec-ch-ua-mobile", "?0")
	req.Header.Set("sec-ch-ua-platform", `"Linux"`)
	req.Header.Set("sec-fetch-dest", "empty")
	req.Header.Set("sec-fetch-mode", "cors")
	site := "cross-site"
	if req.URL.Scheme+"://"+req.URL.Host == origin {
		site = "same-origin"
	}
	req.Header.Set("sec-fetch-site", site)
	req.Header.Set("priority", "u=1, i")
}

// api performs a request with one token refresh and 429 back-off.
func api(method, u, referer, origin string, body []byte, ctype string) (int, []byte, error) {
	refreshed := false
	for attempt := 0; attempt < 5; attempt++ {
		tok, err := getToken(false)
		if err != nil {
			return 0, nil, err
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, u, rd)
		if err != nil {
			return 0, nil, err
		}
		setHdrs(req, referer, origin, tok)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := httpc.Do(req)
		if err != nil {
			time.Sleep(1500 * time.Millisecond)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		code := resp.StatusCode
		if (code == 400 || code == 401 || code == 403) && !refreshed {
			getToken(true)
			refreshed = true
			continue
		}
		if code == 429 {
			time.Sleep(time.Duration(2*(attempt+1)) * time.Second)
			continue
		}
		return code, b, nil
	}
	return 0, nil, errors.New("no response from server")
}

// flex accepts a JSON string, number or null and keeps it as text.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flex(s)
		return nil
	}
	t := strings.TrimSpace(string(b))
	if t == "null" {
		t = ""
	}
	*f = flex(t)
	return nil
}

func (f flex) float() float64 {
	v, _ := strconv.ParseFloat(string(f), 64)
	return v
}

type Img struct {
	URL string `json:"url"`
}

type Item struct {
	SubjectID   flex   `json:"subjectId"`
	DetailPath  string `json:"detailPath"`
	Title       string `json:"title"`
	ReleaseDate string `json:"releaseDate"`
	SubjectType int    `json:"subjectType"`
	Imdb        flex   `json:"imdbRatingValue"`
	Description flex   `json:"description"`
	Cover       *Img   `json:"cover"`
	Stills      *Img   `json:"stills"`
	Trailer     *struct {
		Cover *Img `json:"cover"`
	} `json:"trailer"`
}

type ItemOut struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Title  string `json:"title"`
	Year   string `json:"year"`
	Series bool   `json:"series"`
	Imdb   string `json:"imdb"`
	Desc   string `json:"desc"`
	Cover  string `json:"cover"`
	Still  string `json:"still"`
}

func imgProxy(i *Img) string { return imgProxyW(i, 360) }

// imgProxyW asks for a resized copy (width in pixels) so phones never download the huge originals.
func imgProxyW(i *Img, w int) string {
	if i == nil || i.URL == "" {
		return ""
	}
	return "/api/mb/img?u=" + url.QueryEscape(i.URL) + "&w=" + strconv.Itoa(w)
}

func toOut(it Item) ItemOut {
	year := it.ReleaseDate
	if len(year) > 4 {
		year = year[:4]
	}
	still := imgProxyW(it.Stills, 800)
	if still == "" && it.Trailer != nil {
		still = imgProxyW(it.Trailer.Cover, 800)
	}
	return ItemOut{
		ID: string(it.SubjectID), Path: it.DetailPath, Title: it.Title, Year: year,
		Series: it.SubjectType == 2, Imdb: string(it.Imdb), Desc: string(it.Description),
		Cover: imgProxy(it.Cover), Still: still,
	}
}

func searchAll(keyword string) ([]Item, error) {
	var items []Item
	for page := 1; ; page++ {
		body, _ := json.Marshal(map[string]any{
			"keyword": keyword, "page": page, "perPage": 0, "subjectType": 0})
		code, b, err := api("POST", searchAPI+"/subject/search",
			"https://movieboxhd.net/", "https://movieboxhd.net", body, "application/json")
		if err != nil {
			return nil, err
		}
		if code != 200 {
			return nil, fmt.Errorf("search failed (%d)", code)
		}
		var r struct {
			Data struct {
				Items []Item `json:"items"`
				Pager struct {
					HasMore bool `json:"hasMore"`
				} `json:"pager"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("search: bad response: %w", err)
		}
		for _, it := range r.Data.Items {
			if it.SubjectType == 1 || it.SubjectType == 2 {
				items = append(items, it)
			}
		}
		if !r.Data.Pager.HasMore || page >= 10 {
			break
		}
	}
	return items, nil
}

func pageURL(path, id string) string {
	return fmt.Sprintf("%s/play/%s?page_from=search_detail&id=%s&type=/movie/detail",
		siteOrigin, url.PathEscape(path), url.QueryEscape(id))
}

type Dl struct {
	URL        string `json:"url"`
	Resolution flex   `json:"resolution"`
	Size       flex   `json:"size"`
	VipLocked  bool   `json:"vipLocked"`
	ID         flex   `json:"id"`
	Format     string `json:"format"`
}

func (d Dl) res() int { return int(d.Resolution.float()) }

type Cap struct {
	Lan     string `json:"lan"`
	LanName string `json:"lanName"`
	URL     string `json:"url"`
}

type Sources struct {
	Downloads []Dl
	Captions  []Cap
	fetched   time.Time
}

var (
	srcMu    sync.Mutex
	srcCache = map[string]*Sources{}
)

const srcTTL = 4 * time.Minute

func getSources(id, path string, se, ep int, fresh bool) (*Sources, error) {
	key := fmt.Sprintf("%s|%d|%d", id, se, ep)
	srcMu.Lock()
	if c, ok := srcCache[key]; ok && !fresh && time.Since(c.fetched) < srcTTL {
		srcMu.Unlock()
		return c, nil
	}
	srcMu.Unlock()

	ref := pageURL(path, id)
	seS, epS := "", ""
	if se > 0 {
		seS, epS = strconv.Itoa(se), strconv.Itoa(ep)
	}
	oldRef := fmt.Sprintf("https://mzfi.me/spa/videoPlayPage/movies/%s?id=%s&detailSe=%s&detailEp=%s&lang=en&type=%%2Fmovie%%2Fdetail&page_from=search_detail",
		url.PathEscape(path), url.QueryEscape(id), seS, epS)

	base := url.Values{"subjectId": {id}, "se": {strconv.Itoa(se)}, "ep": {strconv.Itoa(ep)}, "detailPath": {path}}

	var (
		wg             sync.WaitGroup
		dlList, plList []Dl
		caps           []Cap
		dlErr, plErr   error
	)
	wg.Add(2)

	// 1) the old /subject/download list (kept as a second source)
	go func() {
		defer wg.Done()
		code, b, err := api("GET", dlAPI+"/subject/download?"+base.Encode(), oldRef, "https://mzfi.me", nil, "")
		if err != nil {
			dlErr = err
			return
		}
		if code != 200 {
			dlErr = fmt.Errorf("download lookup failed (%d)", code)
			return
		}
		var r struct {
			Code int `json:"code"`
			Data struct {
				Downloads []Dl  `json:"downloads"`
				Captions  []Cap `json:"captions"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			dlErr = err
			return
		}
		if r.Code == 0 {
			dlList, caps = r.Data.Downloads, r.Data.Captions
		}
	}()

	// 2) /subject/play on BOTH hosts: movieboxhd.net gives links that are known to work,
	// mzfi.me gives the extra qualities (720p and up). The merge below keeps the best of both.
	go func() {
		defer wg.Done()
		var firstErr error
		got := false
		for _, h := range []struct{ api, ref, origin string }{
			{playAPI, ref, siteOrigin},
			{dlAPI, oldRef, "https://mzfi.me"},
		} {
			l, err := fetchPlay(h.api, h.ref, h.origin, base)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			got = true
			plList = append(plList, l...)
		}
		if !got {
			plErr = firstErr
		}
	}()
	wg.Wait()

	if dlErr != nil && plErr != nil {
		return nil, dlErr
	}

	// Merge by resolution: a playable link always wins over a locked or empty one;
	// when both lists have a playable link, the /subject/play one is used.
	usable := func(d Dl) bool { return d.URL != "" && !d.VipLocked }
	byRes := map[int]Dl{}
	for _, d := range append(append([]Dl{}, plList...), dlList...) {
		if isAdClip(d.URL) {
			continue
		}
		cur, ok := byRes[d.res()]
		if !ok || (!usable(cur) && usable(d)) {
			byRes[d.res()] = d
		}
	}
	merged := make([]Dl, 0, len(byRes))
	for _, d := range byRes {
		merged = append(merged, d)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].res() < merged[j].res() })

	// Subtitles: if the old list had none, ask the caption endpoint using a real stream id.
	if len(caps) == 0 {
		for _, d := range merged {
			if !usable(d) || d.ID == "" {
				continue
			}
			f := d.Format
			if f == "" {
				f = "MP4"
			}
			cq := url.Values{"format": {f}, "id": {string(d.ID)}, "subjectId": {id}, "detailPath": {path}}
			code, b, err := api("GET", searchAPI+"/subject/caption?"+cq.Encode(), ref, siteOrigin, nil, "")
			if err == nil && code == 200 {
				var cr struct {
					Data struct {
						Captions []Cap `json:"captions"`
					} `json:"data"`
				}
				if json.Unmarshal(b, &cr) == nil {
					caps = cr.Data.Captions
				}
			}
			break // one try is enough
		}
	}

	s := &Sources{Downloads: merged, Captions: caps, fetched: time.Now()}
	if len(merged) > 0 || (dlErr == nil && plErr == nil) {
		srcMu.Lock()
		srcCache[key] = s
		srcMu.Unlock()
	}
	return s, nil
}

// isAdClip is true for the short advert MovieBox serves instead of the film when it does not
// trust the request. Those links are on macdn.aoneroom.com; the real films are on hakunaymatata.com.
func isAdClip(u string) bool {
	return strings.Contains(u, "macdn.aoneroom.com")
}

func available(dls []Dl) []Dl {
	var out []Dl
	for _, d := range dls {
		if d.URL != "" && !d.VipLocked {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].res() < out[j].res() })
	return out
}

// matchQuality mirrors the Python version: same res, else best lower, else first.
func matchQuality(dls []Dl, res int) (Dl, bool) {
	av := available(dls)
	if len(av) == 0 {
		return Dl{}, false
	}
	if res <= 0 {
		return av[len(av)-1], true
	}
	for _, d := range av {
		if d.res() == res {
			return d, true
		}
	}
	var lower *Dl
	for i := range av {
		if av[i].res() < res {
			lower = &av[i]
		}
	}
	if lower != nil {
		return *lower, true
	}
	return av[0], true
}

// ====================== helpers ======================

func safeName(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ' || c == '-' || c == '_' || c == '.' {
			b.WriteRune(c)
		}
	}
	return strings.ReplaceAll(strings.TrimSpace(b.String()), " ", "_")
}


func httpErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func intParam(r *http.Request, name string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil && v >= 0 {
		return v
	}
	return def
}

// ====================== handlers ======================

func handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, 200, []ItemOut{})
		return
	}
	items, err := searchAll(q)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	out := make([]ItemOut, 0, len(items))
	for _, it := range items {
		out = append(out, toOut(it))
	}
	writeJSON(w, 200, out)
}

func handleSources(w http.ResponseWriter, r *http.Request) {
	id, path := r.URL.Query().Get("id"), r.URL.Query().Get("path")
	if id == "" || path == "" {
		httpErr(w, 400, "id and path required")
		return
	}
	s, err := getSources(id, path, intParam(r, "se", 0), intParam(r, "ep", 0), false)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	type q struct {
		Res    int     `json:"res"`
		SizeMB float64 `json:"sizeMB"`
		Locked bool    `json:"locked"`
		Format string  `json:"format"`
	}
	type c struct {
		Lan  string `json:"lan"`
		Name string `json:"name"`
	}
	// file format comes from the real file URL (e.g. mp4), never guessed
	format := func(raw string) string {
		pu, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		e := strings.TrimPrefix(strings.ToLower(filepath.Ext(pu.Path)), ".")
		if len(e) > 5 {
			return ""
		}
		return e
	}
	qs := []q{}
	all := append([]Dl(nil), s.Downloads...)
	sort.Slice(all, func(i, j int) bool { return all[i].res() < all[j].res() })
	for _, d := range all {
		qs = append(qs, q{d.res(), d.Size.float() / 1048576, d.VipLocked || d.URL == "", format(d.URL)})
	}
	caps := []c{}
	sc := append([]Cap(nil), s.Captions...)
	sort.SliceStable(sc, func(i, j int) bool {
		if (sc[i].Lan == "en") != (sc[j].Lan == "en") {
			return sc[i].Lan == "en"
		}
		return sc[i].LanName < sc[j].LanName
	})
	for _, cp := range sc {
		caps = append(caps, c{cp.Lan, cp.LanName})
	}
	writeJSON(w, 200, map[string]any{
		"available": len(available(s.Downloads)) > 0,
		"qualities": qs,
		"captions":  caps,
	})
}

var mediaClient = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	IdleConnTimeout:       90 * time.Second,
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   16,
	ReadBufferSize:        256 << 10,
	WriteBufferSize:       64 << 10,
	DisableCompression:    true,
}}

// proxyMedia streams the CDN file to the browser (Range supported).
// Returns expired=true (nothing written) when the signed URL was rejected.
func proxyMedia(w http.ResponseWriter, r *http.Request, d Dl, ref, filename string, attach bool) (expired bool) {
	req, err := http.NewRequestWithContext(r.Context(), "GET", d.URL, nil)
	if err != nil {
		httpErr(w, 502, err.Error())
		return false
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", ref)
	req.Header.Set("Origin", siteOrigin)
	req.Header.Set("Accept-Encoding", "identity")
	if rg := r.Header.Get("Range"); rg != "" {
		req.Header.Set("Range", rg)
	}
	resp, err := mediaClient.Do(req)
	if err != nil {
		httpErr(w, 502, "upstream error: "+err.Error())
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == 403 || resp.StatusCode == 410 {
		return true
	}
	if resp.StatusCode != 200 && resp.StatusCode != 206 && resp.StatusCode != 416 {
		httpErr(w, 502, fmt.Sprintf("CDN returned %d", resp.StatusCode))
		return false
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
	ct := resp.Header.Get("Content-Type")
	if ct == "" || strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "binary/") {
		ct = "video/mp4"
	}
	h.Set("Content-Type", ct)
	if attach {
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
	return false
}

func handleStream(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	id, path := qv.Get("id"), qv.Get("path")
	se, ep := intParam(r, "se", 0), intParam(r, "ep", 0)
	res := intParam(r, "res", 0)
	if id == "" || path == "" {
		httpErr(w, 400, "id and path required")
		return
	}
	attach := qv.Get("dl") == "1"
	for attempt := 0; attempt < 2; attempt++ {
		s, err := getSources(id, path, se, ep, attempt == 1)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		d, ok := matchQuality(s.Downloads, res)
		if !ok {
			httpErr(w, 404, "nothing available for this account")
			return
		}
		name := safeName(qv.Get("title"))
		if name == "" {
			name = "video"
		}
		if qv.Get("series") == "1" {
			name += fmt.Sprintf("_S%02dE%02d", se, ep)
		}
		filename := fmt.Sprintf("%s_%dp.mp4", name, d.res())
		if !proxyMedia(w, r, d, pageURL(path, id), filename, attach) {
			return
		}
		// signed URL expired: loop once more with fresh sources
	}
	httpErr(w, 502, "download link expired and refresh failed")
}

var mbSrtTime = regexp.MustCompile(`(\d{2}:\d{2}:\d{2}),(\d{3})`)

func handleSub(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	id, path, lan := qv.Get("id"), qv.Get("path"), qv.Get("lan")
	s, err := getSources(id, path, intParam(r, "se", 0), intParam(r, "ep", 0), false)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	var cap *Cap
	for i := range s.Captions {
		if s.Captions[i].Lan == lan {
			cap = &s.Captions[i]
			break
		}
	}
	if cap == nil || cap.URL == "" {
		httpErr(w, 404, "subtitle not found")
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "GET", cap.URL, nil)
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpc.Do(req)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if qv.Get("raw") == "1" {
		name := safeName(qv.Get("title"))
		if name == "" {
			name = "subtitle"
		}
		w.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s.srt"`, name, cap.Lan))
		w.Write(b)
		return
	}
	txt := strings.ReplaceAll(string(b), "\r\n", "\n")
	if !strings.HasPrefix(strings.TrimSpace(txt), "WEBVTT") {
		txt = "WEBVTT\n\n" + mbSrtTime.ReplaceAllString(txt, "$1.$2")
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Write([]byte(txt))
}

var imgClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	},
}

// at most 10 pictures are fetched from the CDN at the same time
var imgSem = make(chan struct{}, 10)

var hostOKCache sync.Map // host -> time of the last good check

func hostIsPublic(host string) bool {
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	if t, ok := hostOKCache.Load(host); ok && time.Since(t.(time.Time)) < 30*time.Minute {
		return true // no DNS lookup for every single picture
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return false
		}
	}
	hostOKCache.Store(host, time.Now())
	return true
}

type imgEntry struct {
	ct   string
	data []byte
}

var (
	imgMemMu sync.Mutex
	imgMem   = map[string]imgEntry{}
)

// handleImg proxies a cover and keeps a copy in memory and on disk, so the next
// visit (and the next app start) shows covers instantly.
func handleImg(w http.ResponseWriter, r *http.Request) {
	u, err := url.Parse(r.URL.Query().Get("u"))
	if err != nil || u.Scheme != "https" || !hostIsPublic(u.Hostname()) {
		httpErr(w, 400, "bad image url")
		return
	}
	if wv := intParam(r, "w", 0); wv >= 80 && wv <= 1200 && strings.HasSuffix(u.Hostname(), "aoneroom.com") {
		q := u.Query()
		q.Set("x-oss-process", "image/resize,w_"+strconv.Itoa(wv))
		u.RawQuery = q.Encode()
	}
	key := makeID(u.String())
	send := func(ct string, data []byte) {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=604800")
		_, _ = w.Write(data)
	}
	remember := func(ct string, data []byte) {
		imgMemMu.Lock()
		if len(imgMem) >= 300 {
			for k := range imgMem {
				delete(imgMem, k)
				break
			}
		}
		imgMem[key] = imgEntry{ct, data}
		imgMemMu.Unlock()
	}
	imgMemMu.Lock()
	e, ok := imgMem[key]
	imgMemMu.Unlock()
	if ok {
		send(e.ct, e.data)
		return
	}
	base := filepath.Join(os.TempDir(), "tvp-mbimg", key)
	if data, err := os.ReadFile(base + ".img"); err == nil && len(data) > 0 {
		ct := "image/jpeg"
		if b, err := os.ReadFile(base + ".ct"); err == nil && strings.HasPrefix(string(b), "image/") {
			ct = strings.TrimSpace(string(b))
		}
		remember(ct, data)
		send(ct, data)
		return
	}
	select {
	case imgSem <- struct{}{}:
		defer func() { <-imgSem }()
	case <-r.Context().Done():
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "GET", u.String(), nil)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://movieboxhd.net/")
	req.Header.Set("Origin", "https://movieboxhd.net")
	resp, err := imgClient.Do(req)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		httpErr(w, 502, fmt.Sprintf("image upstream %d", resp.StatusCode))
		return
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		httpErr(w, 502, "not an image")
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil || len(data) == 0 {
		httpErr(w, 502, "image read failed")
		return
	}
	remember(ct, data)
	if os.MkdirAll(filepath.Dir(base), 0o750) == nil { // best effort: ignore disk errors
		_ = os.WriteFile(base+".ct", []byte(ct), 0o640)
		_ = os.WriteFile(base+".img", data, 0o640)
	}
	send(ct, data)
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	tokMu.Lock()
	t := token
	tokMu.Unlock()
	exp := jwtExp(t)
	writeJSON(w, 200, map[string]any{
		"hasToken": valid(t, 0),
		"expires":  exp,
		"file":     tokenFile(),
	})
}

func handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpErr(w, 405, "POST only")
		return
	}
	var p struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&p); err != nil {
		httpErr(w, 400, "bad json")
		return
	}
	t := clean(p.Token)
	if jwtExp(t) == 0 {
		httpErr(w, 400, "that doesn't look like a valid token")
		return
	}
	tokMu.Lock()
	token = t
	tokMu.Unlock()
	saveToken(t)
	writeJSON(w, 200, map[string]string{"status": "saved"})
}

// ====================== browse / home / detail ======================

// BItem is a list entry from the browse/home endpoints (adds genre + country).
type BItem struct {
	Item
	Genre   string `json:"genre"`
	Country string `json:"countryName"`
}

type BOut struct {
	ItemOut
	Genre   string `json:"genre"`
	Country string `json:"country"`
}

func toBOut(b BItem) BOut {
	return BOut{ItemOut: toOut(b.Item), Genre: b.Genre, Country: b.Country}
}

func toBOuts(in []BItem) []BOut {
	out := make([]BOut, 0, len(in))
	for _, b := range in {
		if (b.SubjectType == 1 || b.SubjectType == 2) && b.DetailPath != "" {
			out = append(out, toBOut(b))
		}
	}
	return out
}

// bffGet calls a read-only endpoint on the same API the website uses.
func bffGet(path string, q url.Values) ([]byte, error) {
	u := searchAPI + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	code, b, err := api("GET", u, "https://movieboxhd.net/", "https://movieboxhd.net", nil, "")
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("%s failed (%d)", path, code)
	}
	return b, nil
}

const defaultTab = "ONEROOM_MOVIE"

func tabParam(r *http.Request) string {
	t := strings.TrimSpace(r.URL.Query().Get("tab"))
	if t == "" || len(t) > 40 {
		return defaultTab
	}
	for _, c := range t {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return defaultTab
		}
	}
	return t
}

// handleHome: banner + every row the site's own home tab returns, plus the
// "hot" rows from everyone-search. Only rows that really have items are sent.
func handleHome(w http.ResponseWriter, r *http.Request) {
	tab := tabParam(r)
	b, err := bffGet("/tab-operating", url.Values{"tabId": {tab}, "host": {"movieboxhd.net"}})
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	var op struct {
		Data struct {
			OperatingList []struct {
				Type     string  `json:"type"`
				Title    string  `json:"title"`
				Subjects []BItem `json:"subjects"`
				Banner   *struct {
					Items []struct {
						Image   *Img   `json:"image"`
						Subject *BItem `json:"subject"`
					} `json:"items"`
				} `json:"banner"`
			} `json:"operatingList"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &op); err != nil {
		httpErr(w, 502, "home: bad response: "+err.Error())
		return
	}
	type section struct {
		Title string `json:"title"`
		Items []BOut `json:"items"`
	}
	banner := []BOut{}
	sections := []section{}
	for _, o := range op.Data.OperatingList {
		if o.Banner != nil {
			for _, bi := range o.Banner.Items {
				if bi.Subject == nil || bi.Subject.DetailPath == "" {
					continue
				}
				x := toBOut(*bi.Subject)
				if s := imgProxyW(bi.Image, 960); s != "" {
					x.Still = s
				}
				banner = append(banner, x)
			}
		}
		if items := toBOuts(o.Subjects); len(items) > 0 {
			sections = append(sections, section{o.Title, items})
		}
	}
	// "hot" rows (movies / series) from everyone-search; optional
	if hb, err := bffGet("/subject/everyone-search", nil); err == nil {
		var hot struct {
			Data struct {
				Hot []struct {
					Name  string  `json:"name"`
					Items []BItem `json:"items"`
				} `json:"hot"`
			} `json:"data"`
		}
		if json.Unmarshal(hb, &hot) == nil {
			for _, h := range hot.Data.Hot {
				if items := toBOuts(h.Items); len(items) > 0 {
					sections = append(sections, section{"Hot " + h.Name, items})
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"banner": banner, "sections": sections})
}

type trendPage struct {
	items   []BItem
	hasMore bool
	err     error
}

// fetchTrending reads one page of one tab from the site's trending list.
// A 400 means the site has no page that deep, so it counts as the end of the list, not a failure.
func fetchTrending(tab string, page int) trendPage {
	b, err := bffGet("/subject/trending", url.Values{
		"tabId": {tab}, "page": {strconv.Itoa(page)}, "perPage": {"18"}})
	if err != nil {
		if strings.Contains(err.Error(), "(400)") {
			return trendPage{hasMore: false}
		}
		return trendPage{err: err}
	}
	var rr struct {
		Data struct {
			SubjectList []BItem `json:"subjectList"`
			Pager       struct {
				HasMore bool `json:"hasMore"`
			} `json:"pager"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &rr); err != nil {
		return trendPage{err: err}
	}
	return trendPage{items: rr.Data.SubjectList, hasMore: rr.Data.Pager.HasMore}
}

// Genre names the site's own filter accepts, keyed by lowercase. Anything else is ignored.
var siteGenres = map[string]string{
	"action": "Action", "adventure": "Adventure", "animation": "Animation", "anime": "Anime",
	"biography": "Biography", "comedy": "Comedy", "crime": "Crime", "documentary": "Documentary",
	"drama": "Drama", "family": "Family", "fantasy": "Fantasy", "history": "History",
	"horror": "Horror", "music": "Music", "musical": "Musical", "mystery": "Mystery",
	"romance": "Romance", "sci-fi": "Sci-Fi", "short": "Short", "sport": "Sport",
	"thriller": "Thriller", "war": "War", "western": "Western",
}

// fetchFilter reads one page of the site's own filter list, the one its Movie and TV pages
// scroll through. channel 1 = movies, 2 = TV shows. It sends exactly what the website sends:
// genre, country and year, each "All" when not chosen.
func fetchFilter(channel int, genre, year, country string, page int) trendPage {
	if year == "" {
		year = "All"
	}
	if country == "" {
		country = "All"
	}
	g := genre
	if g == "" {
		g = "All"
	}
	req := map[string]any{"page": page, "perPage": 28, "channelId": channel,
		"genre": g, "country": country, "year": year}
	body, _ := json.Marshal(req)
	code, b, err := api("POST", searchAPI+"/subject/filter",
		"https://movieboxhd.net/", "https://movieboxhd.net", body, "application/json")
	if err == nil && code != 200 {
		if code == 400 && page > 1 {
			return trendPage{} // no page that deep: the end of this list
		}
		err = fmt.Errorf("filter failed (%d)", code)
	}
	if err != nil {
		if genre == "" && year == "All" && country == "All" { // plain "All": fall back to trending
			tab := "ONEROOM_MOVIE"
			if channel == 2 {
				tab = "ONEROOM_TV"
			}
			return fetchTrending(tab, page)
		}
		return trendPage{err: err}
	}
	var rr struct {
		Data struct {
			Items []BItem `json:"items"`
			Pager struct {
				HasMore bool `json:"hasMore"`
			} `json:"pager"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &rr); err != nil {
		return trendPage{err: err}
	}
	return trendPage{items: rr.Data.Items, hasMore: rr.Data.Pager.HasMore}
}

// handleBrowse: endless list from the site's own filter.
//   type  = movie | series | all   (all mixes movies and TV shows)
//   genre = comma list, for example animation,anime  (empty = every genre)
// Each request returns the next page of every type and genre asked for, mixed together.
func handleBrowse(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := intParam(r, "page", 1)
	if page < 1 {
		page = 1
	}
	var channels []int
	switch q.Get("type") {
	case "movie":
		channels = []int{1}
	case "series":
		channels = []int{2}
	default:
		channels = []int{1, 2}
	}
	genres := []string{}
	seenG := map[string]bool{}
	for _, g := range strings.Split(q.Get("genre"), ",") {
		if name := siteGenres[strings.ToLower(strings.TrimSpace(g))]; name != "" && !seenG[name] {
			seenG[name] = true
			genres = append(genres, name)
		}
	}
	if len(genres) == 0 {
		genres = []string{""}
	}

	year := strings.TrimSpace(q.Get("year"))
	country := strings.TrimSpace(q.Get("country"))
	type combo struct {
		ch int
		g  string
	}
	var combos []combo
	for _, ch := range channels {
		for _, g := range genres {
			combos = append(combos, combo{ch, g})
		}
	}
	res := make([]trendPage, len(combos))
	var wg sync.WaitGroup
	for i, c := range combos {
		wg.Add(1)
		go func(i int, c combo) {
			defer wg.Done()
			res[i] = fetchFilter(c.ch, c.g, year, country, page)
		}(i, c)
	}
	wg.Wait()

	// Mix the lists one title at a time, so movies and shows (or two genres) alternate.
	out := []BItem{}
	seenID := map[flex]bool{}
	for i := 0; ; i++ {
		added := false
		for _, p := range res {
			if i < len(p.items) {
				added = true
				it := p.items[i]
				if !seenID[it.SubjectID] {
					seenID[it.SubjectID] = true
					out = append(out, it)
				}
			}
		}
		if !added {
			break
		}
	}
	hasMore, okCount := false, 0
	var firstErr error
	for _, p := range res {
		if p.err != nil {
			firstErr = p.err
			continue
		}
		okCount++
		if p.hasMore {
			hasMore = true
		}
	}
	if okCount == 0 && firstErr != nil {
		httpErr(w, 502, firstErr.Error())
		return
	}
	if firstErr != nil {
		hasMore = true // one list failed; the next request tries it again
	}
	writeJSON(w, 200, map[string]any{"items": toBOuts(out), "hasMore": hasMore, "next": page + 1})
}

// handleTabs: tabs the site really serves. Each candidate is probed and only
// listed if it returns results.
var (
	tabMu    sync.Mutex
	tabCache []map[string]string
)

func handleTabs(w http.ResponseWriter, r *http.Request) {
	tabMu.Lock()
	defer tabMu.Unlock()
	if len(tabCache) > 0 {
		writeJSON(w, 200, tabCache)
		return
	}
	cands := []struct{ ID, Label string }{{"ONEROOM_MOVIE", "Movies"}, {"ONEROOM_TV", "Series"}}
	out := []map[string]string{}
	for _, c := range cands {
		b, err := bffGet("/subject/trending", url.Values{"tabId": {c.ID}, "page": {"1"}, "perPage": {"18"}})
		if err != nil {
			continue
		}
		var rr struct {
			Data struct {
				SubjectList []BItem `json:"subjectList"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &rr) == nil && len(toBOuts(rr.Data.SubjectList)) > 0 {
			out = append(out, map[string]string{"id": c.ID, "label": c.Label})
		}
	}
	if len(out) > 0 {
		tabCache = out
	}
	writeJSON(w, 200, out)
}

// handleDetail: description, genre, cast and the REAL season/episode list.
// Add &raw=1 to see the unmodified upstream JSON (useful for debugging).
func handleDetail(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		httpErr(w, 400, "path required")
		return
	}
	var b []byte
	var lastErr error
	for _, ep := range []string{"/detail", "/subject/detail"} {
		x, err := bffGet(ep, url.Values{"detailPath": {path}})
		if err == nil && bytes.Contains(x, []byte(`"subject"`)) {
			b = x
			break
		}
		lastErr = err
	}
	if b == nil {
		msg := "detail lookup failed"
		if lastErr != nil {
			msg += ": " + lastErr.Error()
		}
		httpErr(w, 502, msg)
		return
	}
	if r.URL.Query().Get("raw") == "1" {
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
		return
	}
	var d struct {
		Data struct {
			Subject struct {
				Description flex   `json:"description"`
				Genre       string `json:"genre"`
				Country     string `json:"countryName"`
				Imdb        flex   `json:"imdbRatingValue"`
				Duration    flex   `json:"duration"`
				StaffList   []struct {
					Name string `json:"name"`
				} `json:"staffList"`
			} `json:"subject"`
			Stars []struct {
				StaffID   flex   `json:"staffId"`
				StaffType int    `json:"staffType"`
				Name      string `json:"name"`
				Character string `json:"character"`
				AvatarURL string `json:"avatarUrl"`
			} `json:"stars"`
			Resource struct {
				Seasons []struct {
					Se    flex `json:"se"`
					MaxEp flex `json:"maxEp"`
					AllEp flex `json:"allEp"`
				} `json:"seasons"`
			} `json:"resource"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		httpErr(w, 502, "detail: bad response: "+err.Error())
		return
	}
	type seasonOut struct {
		Se  int   `json:"se"`
		Eps []int `json:"eps"`
	}
	seasons := []seasonOut{}
	for _, s := range d.Data.Resource.Seasons {
		se := int(s.Se.float())
		if se < 1 {
			continue
		}
		eps := []int{}
		for _, part := range strings.Split(string(s.AllEp), ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				eps = append(eps, n)
			}
		}
		if len(eps) == 0 {
			for n := 1; n <= int(s.MaxEp.float()); n++ {
				eps = append(eps, n)
			}
		}
		sort.Ints(eps)
		if len(eps) > 0 {
			seasons = append(seasons, seasonOut{se, eps})
		}
	}
	sort.Slice(seasons, func(i, j int) bool { return seasons[i].Se < seasons[j].Se })
	cast := []string{}
	for _, st := range d.Data.Subject.StaffList {
		if st.Name != "" && len(cast) < 8 {
			cast = append(cast, st.Name)
		}
	}
	type starOut struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Role   string `json:"role"`
		Avatar string `json:"avatar"`
		Kind   string `json:"kind"`
	}
	stars := []starOut{}
	seenStar := map[string]bool{}
	for _, st := range d.Data.Stars {
		sid := string(st.StaffID)
		if sid == "" || st.Name == "" || seenStar[sid] {
			continue
		}
		seenStar[sid] = true
		kind := "actor"
		switch st.StaffType {
		case 2:
			kind = "director"
		case 3:
			kind = "writer"
		}
		av := ""
		if st.AvatarURL != "" {
			av = "/api/mb/img?u=" + url.QueryEscape(st.AvatarURL)
		}
		stars = append(stars, starOut{sid, st.Name, st.Character, av, kind})
		if kind == "actor" && len(cast) < 8 {
			cast = append(cast, st.Name)
		}
	}
	writeJSON(w, 200, map[string]any{
		"desc": string(d.Data.Subject.Description), "genre": d.Data.Subject.Genre,
		"country": d.Data.Subject.Country, "imdb": string(d.Data.Subject.Imdb),
		"duration": int(d.Data.Subject.Duration.float()), "cast": cast, "stars": stars, "seasons": seasons,
	})
}

// handleEpisodes: checks which episodes of a season really have a download.
func handleEpisodes(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	id, path := qv.Get("id"), qv.Get("path")
	se := intParam(r, "se", 0)
	eps := []int{}
	for _, part := range strings.Split(qv.Get("eps"), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
			eps = append(eps, n)
		}
	}
	if id == "" || path == "" || se < 1 || len(eps) == 0 || len(eps) > 300 {
		httpErr(w, 400, "id, path, se and eps required")
		return
	}
	type epRes struct {
		Ep        int  `json:"ep"`
		Available bool `json:"available"`
		Checked   bool `json:"checked"`
	}
	out := make([]epRes, len(eps))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, ep := range eps {
		wg.Add(1)
		go func(i, ep int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s, err := getSources(id, path, se, ep, false)
			if err != nil {
				out[i] = epRes{ep, false, false}
				return
			}
			out[i] = epRes{ep, len(available(s.Downloads)) > 0, true}
		}(i, ep)
	}
	wg.Wait()
	writeJSON(w, 200, out)
}

// registerMovieBoxRoutes mounts every MovieBox endpoint on the TV Player server.
// Everything is under /api/mb/ so nothing can clash with the player's own endpoints.
func (a *app) registerMovieBoxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mb/search", handleSearch)
	mux.HandleFunc("GET /api/mb/home", handleHome)
	mux.HandleFunc("GET /api/mb/browse", handleBrowse)
	mux.HandleFunc("GET /api/mb/tabs", handleTabs)
	mux.HandleFunc("GET /api/mb/detail", handleDetail)
	mux.HandleFunc("GET /api/mb/episodes", handleEpisodes)
	mux.HandleFunc("GET /api/mb/staff", handleStaff)
	mux.HandleFunc("GET /api/mb/sources", handleSources)
	mux.HandleFunc("GET /api/mb/stream", handleStream)
	mux.HandleFunc("GET /api/mb/sub", handleSub)
	mux.HandleFunc("GET /api/mb/img", handleImg)
	mux.HandleFunc("GET /api/mb/status", handleStatus)
	mux.HandleFunc("POST /api/mb/token", handleToken)

	// Saving to the TV library (downloads, their subtitles, and what is already saved).
	mux.HandleFunc("GET /api/mb/downloads", a.handleMBList)
	mux.HandleFunc("POST /api/mb/downloads", a.handleMBStart)
	mux.HandleFunc("DELETE /api/mb/downloads/{key}", a.handleMBCancel)
	mux.HandleFunc("DELETE /api/mb/downloaded/{key}", a.handleMBDelete)
	mux.HandleFunc("POST /api/mb/downloads/{key}/pause", a.handleMBPause)
	mux.HandleFunc("POST /api/mb/downloads/{key}/resume", a.handleMBResume)
	mux.HandleFunc("GET /api/mb/local-sub", a.handleMBLocalVTT)
	mux.HandleFunc("GET /api/mb/library", a.handleMBLibrary)
	mux.HandleFunc("GET /api/mb/partial", a.handleMBPartial)

	// Bilibili fallback (only used by the page when MovieBox has nothing).
	mux.HandleFunc("GET /api/mb/bili/search", handleBiliSearch)
	mux.HandleFunc("GET /api/mb/bili/info", handleBiliInfo)
	mux.HandleFunc("GET /api/mb/bili/stream", handleBiliStream)
	mux.HandleFunc("GET /api/mb/bili/sub", handleBiliSub)

	// Goojara: fallback for movies, plus its own search results and series.
	mux.HandleFunc("GET /api/mb/goo/search", handleGooSearch)
	mux.HandleFunc("GET /api/mb/goo/find", handleGooFind)
	mux.HandleFunc("GET /api/mb/goo/series", handleGooSeries)
	mux.HandleFunc("GET /api/mb/goo/season", handleGooSeason)
	mux.HandleFunc("GET /api/mb/goo/info", handleGooInfo)
	mux.HandleFunc("GET /api/mb/goo/stream", handleGooStream)
	mux.HandleFunc("GET /api/mb/goo/sub", a.handleGooSub)

	// Get a guest token ready in the background so the first search is fast.
	go func() {
		if _, err := getToken(false); err != nil {
			log.Println("moviebox warning:", err)
		}
	}()

	// Continue any download that was unfinished when the server last stopped.
	go func() {
		a.mbResumeSaved()
		a.mbRecover() // rebuild the list from the files in the video folder
		a.mbRelink()  // give rebuilt items their real MovieBox cover and link
	}()
}



var reDubTag = regexp.MustCompile(`\s*\[[^\]]*\]\s*$`)

// handleStaff lists every title of one cast or crew member (paged, 24 per page).
// Language versions such as "Title [Russian]" are hidden when the plain title exists.
func handleStaff(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" || len(id) > 30 {
		httpErr(w, 400, "id required")
		return
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			httpErr(w, 400, "bad id")
			return
		}
	}
	page := intParam(r, "page", 1)
	if page < 1 {
		page = 1
	}
	b, err := bffGet("/staff/subject-list", url.Values{
		"staffId": {id}, "page": {strconv.Itoa(page)}, "perPage": {"24"}})
	if err != nil {
		if strings.Contains(err.Error(), "(400)") && page > 1 {
			writeJSON(w, 200, map[string]any{"items": []BOut{}, "hasMore": false, "next": page + 1})
			return
		}
		httpErr(w, 502, err.Error())
		return
	}
	var rr struct {
		Data struct {
			Items []BItem `json:"items"`
			Pager struct {
				HasMore bool `json:"hasMore"`
			} `json:"pager"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &rr); err != nil {
		httpErr(w, 502, "staff: bad response: "+err.Error())
		return
	}
	yearOf := func(d string) string {
		if len(d) >= 4 {
			return d[:4]
		}
		return d
	}
	seen := map[string]bool{}
	keep := []BItem{}
	for _, it := range rr.Data.Items { // plain titles first
		if reDubTag.MatchString(it.Title) {
			continue
		}
		k := strings.ToLower(it.Title) + "|" + yearOf(it.ReleaseDate)
		if !seen[k] {
			seen[k] = true
			keep = append(keep, it)
		}
	}
	for _, it := range rr.Data.Items { // language versions only when the plain title is not there
		if !reDubTag.MatchString(it.Title) {
			continue
		}
		k := strings.ToLower(reDubTag.ReplaceAllString(it.Title, "")) + "|" + yearOf(it.ReleaseDate)
		if !seen[k] {
			seen[k] = true
			keep = append(keep, it)
		}
	}
	writeJSON(w, 200, map[string]any{"items": toBOuts(keep), "hasMore": rr.Data.Pager.HasMore, "next": page + 1})
}


type findEntry struct {
	it *ItemOut
	at time.Time
}

var (
	findMu    sync.Mutex
	findCache = map[string]findEntry{}
	findGate  = make(chan struct{}, 1) // one MovieBox search at a time
)

// normTitle keeps only letters and digits, so "Spider-Man: No Way Home" equals "Spider Man No Way Home".
func normTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.ReplaceAll(s, "&", " and ")) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func mbSearchOnce(keyword string) ([]Item, error) {
	body, _ := json.Marshal(map[string]any{"keyword": keyword, "page": 1, "perPage": 0, "subjectType": 0})
	code, b, err := api("POST", searchAPI+"/subject/search",
		"https://movieboxhd.net/", "https://movieboxhd.net", body, "application/json")
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("search failed (%d)", code)
	}
	var r struct {
		Data struct {
			Items []Item `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return r.Data.Items, nil
}

// mbFindTitle returns the MovieBox title that is exactly this name (and year), or nil.
// With no year, it only answers when exactly one title matches.
func mbFindTitle(title, year string, series bool) *ItemOut {
	want := normTitle(title)
	if want == "" {
		return nil
	}
	key := want + "|" + year + "|" + strconv.FormatBool(series)
	findMu.Lock()
	if e, ok := findCache[key]; ok && (e.it != nil || time.Since(e.at) < 30*time.Minute) {
		findMu.Unlock()
		return e.it
	}
	findMu.Unlock()

	findGate <- struct{}{}
	items, err := mbSearchOnce(title)
	time.Sleep(250 * time.Millisecond)
	<-findGate
	if err != nil {
		return nil // offline or blocked: do not remember, try again next time
	}
	var hits []ItemOut
	for _, it := range items {
		o := toOut(it)
		if o.Series != series || normTitle(o.Title) != want {
			continue
		}
		if year != "" && o.Year != year {
			continue
		}
		hits = append(hits, o)
	}
	var res *ItemOut
	if len(hits) == 1 || (len(hits) > 1 && year != "") {
		res = &hits[0]
	}
	findMu.Lock()
	findCache[key] = findEntry{it: res, at: time.Now()}
	findMu.Unlock()
	return res
}

// onlineCover gives a movie that is not from MovieBox its real cover picture,
// saved as its library thumbnail. Anything unsure is left to the normal frame grab.
func (a *app) onlineCover(id, path string) {
	if fileExists(a.thumbPath(id)) {
		return
	}
	v := newVideo(path, filepath.Dir(path), 0)
	if v.Kind != "movie" || v.mi.Title == "" {
		return
	}
	year := ""
	if v.mi.Year != 0 {
		year = strconv.Itoa(v.mi.Year)
	}
	it := mbFindTitle(v.mi.Title, year, false)
	if it == nil {
		return
	}
	pic := it.Still
	if pic == "" {
		pic = it.Cover
	}
	a.mbSaveStill(id, pic)
}

// mbRelink links downloads that were rebuilt from file names (ids starting with "local-")
// back to their real MovieBox title: covers, redownload and the badges on search results.
func (a *app) mbRelink() {
	m := a.mb
	type group struct {
		title, year string
		series      bool
		keys        []string
	}
	groups := map[string]*group{}
	m.mu.Lock()
	for k, d := range m.done {
		if !strings.HasPrefix(d.ID, "local-") {
			continue
		}
		gk := normTitle(d.Title) + "|" + d.Year + "|" + strconv.FormatBool(d.Series)
		g := groups[gk]
		if g == nil {
			g = &group{title: d.Title, year: d.Year, series: d.Series}
			groups[gk] = g
		}
		g.keys = append(g.keys, k)
	}
	m.mu.Unlock()

	relinked := 0
	for _, g := range groups {
		it := mbFindTitle(g.title, g.year, g.series)
		if it == nil {
			continue
		}
		pic := it.Still
		if pic == "" {
			pic = it.Cover
		}
		var files []string
		m.mu.Lock()
		for _, k := range g.keys {
			d := m.done[k]
			if d == nil || !strings.HasPrefix(d.ID, "local-") {
				continue
			}
			delete(m.done, k)
			d.ID, d.Path, d.Cover, d.Still = it.ID, it.Path, it.Cover, it.Still
			d.Key = d.mbReq.key()
			m.done[d.Key] = d
			writeMBMeta(d.File, mbMeta{mbReq: d.mbReq, Key: d.Key, Done: true, Quality: d.Quality, Sub: d.Sub, At: d.At})
			files = append(files, d.File)
			relinked++
		}
		m.saveLocked()
		m.mu.Unlock()
		for _, f := range files {
			id := makeID(f)
			_ = os.Remove(a.thumbPath(id)) // replace the plain frame with the real cover
			a.mbSaveStill(id, pic)
		}
	}
	if relinked > 0 {
		log.Printf("moviebox: linked %d rebuilt download(s) to their MovieBox titles", relinked)
		go a.rebuild()
	}
}

// stillWriting reports whether the download for key is still adding data to its .part file.
func (m *mbManager) stillWriting(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[key]
	return j != nil && (j.State == "downloading" || j.State == "waiting")
}

// mp4IndexReady reports whether the MP4 index ('moov') is already inside the saved part.
// A player needs it before it can start. Files that keep it at the end only play once finished.
func mp4IndexReady(f *os.File, have int64) bool {
	pos := int64(0)
	hdr := make([]byte, 16)
	for pos+8 <= have {
		if _, err := f.ReadAt(hdr[:8], pos); err != nil {
			return false
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		typ := string(hdr[4:8])
		if size == 1 {
			if pos+16 > have {
				return false
			}
			if _, err := f.ReadAt(hdr[8:16], pos+8); err != nil {
				return false
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
		} else if size == 0 {
			return false
		}
		if typ == "moov" {
			return pos+size <= have
		}
		if size < 8 {
			return false
		}
		pos += size
	}
	return false
}

func (a *app) handleMBPartial(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	m := a.mb
	m.mu.Lock()
	var final string
	var total int64
	if j := m.jobs[key]; j != nil {
		final, total = j.Final, j.Total
	}
	m.mu.Unlock()
	if final == "" {
		httpErr(w, 404, "This download has nothing saved yet.")
		return
	}

	// Read-only on purpose.
	f, err := os.Open(final + ".part")
	if err != nil {
		f, err = os.Open(final) // it finished a moment ago
	}
	if err != nil {
		httpErr(w, 404, "Nothing is saved yet.")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		httpErr(w, 404, "Nothing is saved yet.")
		return
	}
	have := fi.Size()
	if total < have {
		total = have
	}

	ext := strings.ToLower(filepath.Ext(final))
	switch ext {
	case ".mp4", ".m4v", ".mov":
		if !mp4IndexReady(f, have) {
			httpErr(w, 409, "This file keeps its index at the end, so it can only play once the download finishes.")
			return
		}
	}

	start, end := int64(0), total-1
	ranged := false
	if rg := r.Header.Get("Range"); strings.HasPrefix(rg, "bytes=") && !strings.Contains(rg, ",") {
		spec := strings.TrimPrefix(rg, "bytes=")
		if i := strings.Index(spec, "-"); i >= 0 {
			a0, b0 := spec[:i], spec[i+1:]
			if a0 != "" {
				if v, e := strconv.ParseInt(a0, 10, 64); e == nil {
					start, ranged = v, true
				}
				if b0 != "" {
					if v, e := strconv.ParseInt(b0, 10, 64); e == nil && v < end {
						end = v
					}
				}
			} else if b0 != "" { // "the last N bytes"
				if v, e := strconv.ParseInt(b0, 10, 64); e == nil && v > 0 {
					start, ranged = total-v, true
					if start < 0 {
						start = 0
					}
				}
			}
		}
	}
	// Seeking past what is downloaded cannot work yet.
	if start > have || start > end {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		httpErr(w, 416, "That part is not downloaded yet.")
		return
	}

	ct := "video/mp4"
	switch ext {
	case ".mkv":
		ct = "video/x-matroska"
	case ".webm":
		ct = "video/webm"
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if ranged {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}

	fl, _ := w.(http.Flusher)
	buf := make([]byte, 256<<10)
	pos := start
	lastData := time.Now()
	for pos <= end {
		if r.Context().Err() != nil {
			return
		}
		want := int64(len(buf))
		if rem := end - pos + 1; rem < want {
			want = rem
		}
		got, rerr := f.ReadAt(buf[:want], pos)
		if got > 0 {
			if _, werr := w.Write(buf[:got]); werr != nil {
				return
			}
			pos += int64(got)
			lastData = time.Now()
			continue
		}
		if rerr != nil && rerr != io.EOF {
			return
		}
		// Caught up with the download: wait for more, or stop if it is not writing any more.
		if fl != nil {
			fl.Flush()
		}
		if !m.stillWriting(key) || time.Since(lastData) > 45*time.Second {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}



// fetchPlay asks one host's /subject/play for the stream list of a title or episode.
func fetchPlay(apiBase, ref, origin string, base url.Values) ([]Dl, error) {
	q := url.Values{}
	for k, v := range base {
		q[k] = v
	}
	q.Set("streamSignType", "1")
	code, b, err := api("GET", apiBase+"/subject/play?"+q.Encode(), ref, origin, nil, "")
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("play lookup failed (%d)", code)
	}
	var r struct {
		Code int `json:"code"`
		Data struct {
			Streams []struct {
				ID          flex   `json:"id"`
				Format      string `json:"format"`
				URL         string `json:"url"`
				Resolutions flex   `json:"resolutions"`
				Size        flex   `json:"size"`
				VipLocked   bool   `json:"vipLocked"`
			} `json:"streams"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Dl
	if r.Code != 0 {
		return out, nil
	}
	for _, s := range r.Data.Streams {
		out = append(out, Dl{URL: s.URL, Resolution: s.Resolutions, Size: s.Size,
			VipLocked: s.VipLocked, ID: s.ID, Format: s.Format})
	}
	return out, nil
}