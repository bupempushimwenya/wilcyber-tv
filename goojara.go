
package main

// Goojara (Wootly) fallback for movies MovieBox does not have. wow
// Port of goojara.py: search, resolve the Wootly stream, proxy it (play/download).

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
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
	gooSite   = "https://ww1.goojara.to"
	gooWootly = "https://web.wootly.ch"
	gooUA     = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"
)

var (
	reGooMovie  = regexp.MustCompile(`^[mte][A-Za-z0-9]{5,7}$`)
	reGooLi     = regexp.MustCompile(`(?s)<li\b.*?</li>`)
	reGooHref   = regexp.MustCompile(`href="(?:https?://[^"/]+)?/?([mte][A-Za-z0-9]{5,7})"`)
	reGooStrong = regexp.MustCompile(`(?s)<strong>(.*?)</strong>`)
	reGooYear   = regexp.MustCompile(`\((\d{4})\)`)
	reGooStatic = regexp.MustCompile(`_3chk\(\s*'([^']+)'\s*,\s*'([^']+)'\s*\)`)
	reGooXTok   = regexp.MustCompile(`(?:^|[^A-Za-z0-9])x=([0-9A-Za-z]+)&q=`)
	reGooScript = regexp.MustCompile(`src="([^"]*wootly\.ch/netmin\.js[^"]*)"`)
	reGooIos    = regexp.MustCompile(`iosFix\s*=\s*"([^"]+)"`)
	reGooBtn    = regexp.MustCompile(`(?s)<button\b[^>]*\bdata-id="[^"]*"[^>]*>.*?</button>`)
	reGooIframe = regexp.MustCompile(`(?i)<iframe[^>]+src="([^"]+)"`)
	reGooVd     = regexp.MustCompile(`vd="([^"]+)"`)
	reGooTk     = regexp.MustCompile(`tk="([^"]+)"`)
)


var (
	reGooSeries = regexp.MustCompile(`^t[A-Za-z0-9]{5,7}$`)
	reGooImgTag = regexp.MustCompile(`(?i)<img[^>]+?(?:data-src|src)="([^"]+)"`)
	reGooBg     = regexp.MustCompile(`(?i)url\(\s*['"]?([^'")\s]+)`)
	reGooCover  = regexp.MustCompile(`(?s)class="imrl".*?<img[^>]+src="([^"]+)"`)
	reGooH1     = regexp.MustCompile(`(?s)class="marl">\s*<h1>([^<]*)</h1>`)
	reGooDesc   = regexp.MustCompile(`(?s)class="marl">.*?<p>(.*?)</p>`)
	reGooSeaBtn = regexp.MustCompile(`<button[^>]*\bdata-season="(\d+)"[^>]*>`)
	reGooEpLink = regexp.MustCompile(`(?s)<h1>\s*<a href="/?([A-Za-z0-9]+)">([^<]*)</a>`)
	reGooSea    = regexp.MustCompile(`class="sea">\s*([^<]*?)\s*</span>`)
)

func gooSHA1(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func gooTag(page, id string) string {
	re := regexp.MustCompile(`(?i)<[a-z0-9]+\b[^>]*\sid="` + regexp.QuoteMeta(id) + `"[^>]*>`)
	return re.FindString(page)
}

func gooAttr(tag, name string) string {
	re := regexp.MustCompile(`(?i)(?:^|\s)` + regexp.QuoteMeta(name) + `="([^"]*)"`)
	if m := re.FindStringSubmatch(tag); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

func gooAbs(u string) string {
	if strings.HasPrefix(u, "//") {
		return "https:" + u
	}
	return u
}

// ---------- one browsing session (cookies like the site's own page JS) ----------

type gooSess struct{ c *http.Client }

func newGooSess() *gooSess {
	jar, _ := cookiejar.New(nil)
	return &gooSess{c: &http.Client{Jar: jar, Timeout: 25 * time.Second}}
}

func (s *gooSess) req(method, u string, form url.Values, hdr map[string]string) (string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	rq, err := http.NewRequest(method, u, body)
	if err != nil {
		return "", err
	}
	rq.Header.Set("User-Agent", gooUA)
	rq.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if form != nil {
		rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		rq.Header.Set(k, v)
	}
	resp, err := s.c.Do(rq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return string(b), fmt.Errorf("goojara answered %d", resp.StatusCode)
	}
	return string(b), nil
}

func (s *gooSess) has(site *url.URL, name string) bool {
	for _, c := range s.c.Jar.Cookies(site) {
		if c.Name == name {
			return true
		}
	}
	return false
}

func (s *gooSess) setStatic(page string, site *url.URL) {
	m := reGooStatic.FindStringSubmatch(page)
	if m == nil || s.has(site, m[1]) {
		return
	}
	s.c.Jar.SetCookies(site, []*http.Cookie{{Name: m[1], Value: m[2], Path: "/"}})
}

func (s *gooSess) solve(page string, site *url.URL, token string) error {
	text, err := s.req("POST", page+"?p=2", url.Values{"act": {"1"}},
		map[string]string{"Referer": page, "Origin": gooSite})
	if err != nil {
		return err
	}
	if len(token) < 10 {
		return errors.New("goojara: unexpected page token")
	}
	b := token[len(token)-4:]
	c := token[7:10] + b
	d := token[len(token)-2:]
	dig := func(ch byte) (int, bool) {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		return int(ch - '0'), true
	}
	parts := strings.Split(text, " ")
	d0, ok0 := dig(d[0])
	d1, ok1 := dig(d[1])
	if !ok0 || !ok1 || d0 >= len(parts) || d1 >= len(parts) {
		return errors.New("goojara: cookie challenge not in the expected shape")
	}
	f := strings.ToLower(parts[d0])
	g := parts[d1]
	name := "_"
	for i := 0; i < len(b); i++ {
		n, ok := dig(b[i])
		if !ok || n >= len(f) {
			return errors.New("goojara: cookie challenge failed")
		}
		name += string(f[n])
	}
	src := ""
	for i := 0; i < len(c); i++ {
		n, ok := dig(c[i])
		if !ok || n >= len(g) {
			return errors.New("goojara: cookie challenge failed")
		}
		src += string(g[n])
	}
	if !s.has(site, name) {
		s.c.Jar.SetCookies(site, []*http.Cookie{{Name: name, Value: strings.ToUpper(gooSHA1(src)), Path: "/"}})
	}
	return nil
}

// ---------- search ----------

type gooItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Year  string `json:"year"`
	Kind  string `json:"kind"`
	Cover string `json:"cover,omitempty"`
}

// gooFixURL turns a picture link from the page into a full https link ("" if unusable).
func gooFixURL(u string) string {
	u = html.UnescapeString(strings.TrimSpace(u))
	switch {
	case strings.HasPrefix(u, "//"):
		return "https:" + u
	case strings.HasPrefix(u, "/"):
		return gooSite + u
	case strings.HasPrefix(u, "https://"):
		return u
	case strings.HasPrefix(u, "http://"):
		return "https://" + strings.TrimPrefix(u, "http://")
	}
	return ""
}

func gooSearchTokens(h string) (string, string) {
	rnd := gooAttr(gooTag(h, "res"), "data-rand")
	x := ""
	if m := reGooXTok.FindStringSubmatch(h); m != nil {
		x = m[1]
	}
	return rnd, x
}

// gooParse reads the search answer: movies and series (episodes are skipped).
func gooParse(body string) []gooItem {
	var out []gooItem
	for _, li := range reGooLi.FindAllString(body, -1) {
		m := reGooHref.FindStringSubmatch(li)
		if m == nil || m[1][0] == 'e' {
			continue
		}
		kind := "movie"
		if m[1][0] == 't' {
			kind = "series"
		}
		text := strings.Join(strings.Fields(html.UnescapeString(reHTMLTag.ReplaceAllString(li, " "))), " ")
		title := text
		if sm := reGooStrong.FindStringSubmatch(li); sm != nil {
			title = strings.TrimSpace(html.UnescapeString(reHTMLTag.ReplaceAllString(sm[1], "")))
		}
		year := ""
		if ym := reGooYear.FindStringSubmatch(text); ym != nil {
			year = ym[1]
		}
		title = strings.TrimSpace(reGooYear.ReplaceAllString(title, ""))
		if title == "" {
			continue
		}
		cover := ""
		if im := reGooImgTag.FindStringSubmatch(li); im != nil {
			cover = gooFixURL(im[1])
		}
		if cover == "" {
			if bg := reGooBg.FindStringSubmatch(li); bg != nil {
				cover = gooFixURL(bg[1])
			}
		}
		out = append(out, gooItem{ID: m[1], Title: title, Year: year, Kind: kind, Cover: cover})
	}
	return out
}

// The search tokens live in the page JS and stay valid for a while, so they are kept for 10 minutes.
type gooTok struct {
	s    *gooSess
	rnd  string
	x    string
	used string
	at   time.Time
}

var (
	gooTokMu    sync.Mutex
	gooTokCache *gooTok
)

func gooGetTok() (*gooTok, error) {
	gooTokMu.Lock()
	defer gooTokMu.Unlock()
	if t := gooTokCache; t != nil && time.Since(t.at) < 10*time.Minute {
		return t, nil
	}
	s := newGooSess()
	used := gooSite + "/"
	home, err := s.req("GET", used, nil, nil)
	if err != nil {
		return nil, err
	}
	rnd, xt := gooSearchTokens(home)
	if xt == "" {
		seen := map[string]bool{}
		tries := 0
		for _, m := range reGooHref.FindAllStringSubmatch(home, -1) {
			if seen[m[1]] {
				continue
			}
			seen[m[1]] = true
			if tries >= 4 {
				break
			}
			tries++
			cand := gooSite + "/" + m[1]
			h2, e := s.req("GET", cand, nil, nil)
			if e != nil {
				continue
			}
			if r2, x2 := gooSearchTokens(h2); x2 != "" {
				rnd, xt, home, used = r2, x2, h2, cand
				break
			}
		}
	}
	if xt == "" {
		return nil, errors.New("goojara: search tokens not found (site layout may have changed)")
	}
	if site, e := url.Parse(used); e == nil {
		s.setStatic(home, site)
	}
	t := &gooTok{s: s, rnd: rnd, x: xt, used: used, at: time.Now()}
	gooTokCache = t
	return t, nil
}

// gooSearchAll returns movies and series.
func gooSearchAll(query string) ([]gooItem, error) {
	var lastErr error
	for try := 0; try < 2; try++ {
		t, err := gooGetTok()
		if err != nil {
			return nil, err
		}
		form := url.Values{"x": {t.x}, "q": {query}}
		if t.rnd != "" {
			form.Set("z", t.rnd)
		}
		body, err := t.s.req("POST", gooSite+"/xmre.php", form,
			map[string]string{"Referer": t.used, "Origin": gooSite})
		if err == nil {
			return gooParse(body), nil
		}
		lastErr = err
		gooTokMu.Lock()
		gooTokCache = nil // stale tokens: fetch new ones and try once more
		gooTokMu.Unlock()
	}
	return nil, lastErr
}

// gooSearch is the movies-only search used by the MovieBox fallback.
func gooSearch(query string) ([]gooItem, error) {
	all, err := gooSearchAll(query)
	if err != nil {
		return nil, err
	}
	var out []gooItem
	for _, it := range all {
		if it.Kind == "movie" {
			out = append(out, it)
		}
	}
	return out, nil
}

// ---------- search results with covers, and series ----------

var gooCovers sync.Map

// gooCoverOf reads the poster from the title page (used when the search list has none).
func gooCoverOf(code string) string {
	if v, ok := gooCovers.Load(code); ok {
		return v.(string)
	}
	h, err := newGooSess().req("GET", gooSite+"/"+code, nil, nil)
	if err != nil {
		return ""
	}
	c := ""
	if m := reGooCover.FindStringSubmatch(h); m != nil {
		c = gooFixURL(m[1])
	}
	if c != "" {
		gooCovers.Store(code, c)
	}
	return c
}

// gooCard has the same shape as the MovieBox cards, so the page can show it with makeCard().
type gooCard struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Title  string `json:"title"`
	Year   string `json:"year"`
	Series bool   `json:"series"`
	Imdb   string `json:"imdb"`
	Desc   string `json:"desc"`
	Cover  string `json:"cover"`
	Still  string `json:"still"`
	Genre  string `json:"genre"`
	Goo    bool   `json:"goo"`
}

func handleGooFind(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, 200, map[string]any{"items": []gooCard{}})
		return
	}
	all, err := gooSearchAll(q)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	qw := words(q)
	var keep []gooItem
	for _, it := range all {
		if titleMatches(qw, it.Title) {
			keep = append(keep, it)
		}
	}
	if len(keep) == 0 {
		keep = all
	}
	if len(keep) > 24 {
		keep = keep[:24]
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range keep {
		if keep[i].Cover != "" {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			keep[i].Cover = gooCoverOf(keep[i].ID)
		}(i)
	}
	wg.Wait()
	out := make([]gooCard, 0, len(keep))
	for _, it := range keep {
		cv := ""
		if it.Cover != "" {
			cv = imgProxy(&Img{URL: it.Cover})
		}
		out = append(out, gooCard{ID: it.ID, Path: it.ID, Title: it.Title, Year: it.Year,
			Series: it.Kind == "series", Cover: cv, Genre: "Goojara", Goo: true})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

type gooEp struct {
	Num   string `json:"num"`
	Title string `json:"title"`
	ID    string `json:"id"`
}

func gooEpNum(e gooEp) int {
	n, _ := strconv.Atoi(e.Num)
	return n
}

// gooParseEps reads the episode rows of a series page or of a season answer.
func gooParseEps(h string) []gooEp {
	var out []gooEp
	parts := strings.Split(h, `class="seho"`)
	if len(parts) < 2 {
		return out
	}
	for _, p := range parts[1:] {
		lm := reGooEpLink.FindStringSubmatch(p)
		if lm == nil {
			continue
		}
		num := "?"
		if nm := reGooSea.FindStringSubmatch(p); nm != nil {
			num = strings.TrimSpace(nm[1])
		}
		out = append(out, gooEp{Num: num, Title: strings.TrimSpace(html.UnescapeString(lm[2])), ID: lm[1]})
	}
	sort.SliceStable(out, func(i, j int) bool { return gooEpNum(out[i]) < gooEpNum(out[j]) })
	return out
}

// gooPageInfo returns the series id the site uses, its season numbers, and the season shown by default.
func gooPageInfo(h string) (string, []int, int) {
	sid := gooAttr(gooTag(h, "seon"), "data-id")
	var seasons []int
	seen := map[int]bool{}
	def := 0
	for _, m := range reGooSeaBtn.FindAllStringSubmatch(h, -1) {
		n, _ := strconv.Atoi(m[1])
		if n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		seasons = append(seasons, n)
		if strings.Contains(m[0], "disabled") {
			def = n
		}
	}
	sort.Ints(seasons)
	if def == 0 && len(seasons) > 0 {
		def = seasons[len(seasons)-1]
	}
	return sid, seasons, def
}

func handleGooSeries(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !reGooSeries.MatchString(id) {
		httpErr(w, 400, "bad Goojara series id")
		return
	}
	h, err := newGooSess().req("GET", gooSite+"/"+id, nil, nil)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	sid, seasons, def := gooPageInfo(h)
	if sid == "" || len(seasons) == 0 {
		httpErr(w, 502, "goojara: no seasons found (layout may have changed)")
		return
	}
	title := ""
	if m := reGooH1.FindStringSubmatch(h); m != nil {
		title = strings.TrimSpace(reGooYear.ReplaceAllString(html.UnescapeString(m[1]), ""))
	}
	desc := ""
	if m := reGooDesc.FindStringSubmatch(h); m != nil {
		desc = strings.TrimSpace(html.UnescapeString(reHTMLTag.ReplaceAllString(m[1], "")))
	}
	writeJSON(w, 200, map[string]any{"title": title, "desc": desc, "seasons": seasons, "def": def})
}

func handleGooSeason(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sn, _ := strconv.Atoi(r.URL.Query().Get("s"))
	if !reGooSeries.MatchString(id) || sn < 1 {
		httpErr(w, 400, "id and s required")
		return
	}
	sess := newGooSess()
	page := gooSite + "/" + id
	h, err := sess.req("GET", page, nil, nil)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	if site, e := url.Parse(page); e == nil {
		sess.setStatic(h, site)
	}
	sid, _, def := gooPageInfo(h)
	var eps []gooEp
	if sn == def {
		eps = gooParseEps(h)
	}
	if len(eps) == 0 && sid != "" {
		body, err := sess.req("POST", gooSite+"/xmre.php",
			url.Values{"s": {strconv.Itoa(sn)}, "t": {sid}},
			map[string]string{"Referer": page, "Origin": gooSite})
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		eps = gooParseEps(body)
	}
	if eps == nil {
		eps = []gooEp{}
	}
	writeJSON(w, 200, map[string]any{"episodes": eps})
}

// ---------- resolving the Wootly stream ----------

func gooResolveStream(code string) (string, error) {
	s := newGooSess()
	page := gooSite + "/" + code
	site, err := url.Parse(page)
	if err != nil {
		return "", err
	}
	h0, err := s.req("GET", page, nil, map[string]string{"Referer": gooSite + "/"})
	if err != nil {
		return "", err
	}
	ins := gooAttr(gooTag(h0, "res"), "data-ins")
	pg := gooAttr(gooTag(h0, "vdo"), "data-page")
	token := gooAttr(gooTag(h0, "shd"), "data-ins")
	if ins == "" || pg == "" || token == "" {
		return "", errors.New("goojara: this page has no video (layout changed?)")
	}
	ubv := "0"
	if gooTag(h0, "borg") == "" {
		if t := gooTag(h0, "imdb"); t != "" {
			if v := gooAttr(t, "data-ubv"); v != "" {
				ubv = v
			}
		}
	}
	sm := reGooScript.FindStringSubmatch(h0)
	if sm == nil {
		return "", errors.New("goojara: player script not found")
	}
	nm, err := s.req("GET", gooAbs(sm[1]), nil, map[string]string{"Referer": page})
	if err != nil {
		return "", err
	}
	im := reGooIos.FindStringSubmatch(nm)
	if im == nil {
		return "", errors.New("goojara: player key not found")
	}
	s.setStatic(h0, site)
	if err := s.solve(page, site, token); err != nil {
		return "", err
	}

	sig := strings.ToUpper(gooSHA1(pg + ins + token))
	hsh := gooSHA1(pg + token)
	btnHTML, err := s.req("POST", page+"?p=2&sig="+sig+"&exp="+url.QueryEscape(ins),
		url.Values{"act": {"2"}, "ogn": {pg}, "hash": {hsh}, "ub": {ubv}},
		map[string]string{"Referer": page, "Origin": gooSite})
	if err != nil {
		return "", err
	}
	btns := reGooBtn.FindAllString(btnHTML, -1)
	if len(btns) == 0 {
		return "", errors.New("goojara: no host buttons")
	}
	dataID, host := "", ""
	for _, b := range btns {
		if strings.Contains(strings.ToLower(b), "wootly") {
			dataID, host = gooAttr(b, "data-id"), gooAttr(b, "data-host")
			break
		}
	}
	if dataID == "" {
		for _, b := range btns {
			if gooAttr(b, "data-host") == "1" {
				dataID, host = gooAttr(b, "data-id"), "1"
				break
			}
		}
	}
	if dataID == "" {
		return "", errors.New("goojara: no Wootly host for this title")
	}
	if host == "" {
		host = "1"
	}

	q := url.Values{"p": {dataID}, "h": {host}, "ic": {"true"}, "io": {im[1]}}
	ifr, err := s.req("GET", page+"?"+q.Encode(), nil, map[string]string{"Referer": page})
	if err != nil {
		return "", err
	}
	fm := reGooIframe.FindStringSubmatch(ifr)
	if fm == nil {
		return "", errors.New("goojara: player frame not found")
	}
	iframe := gooAbs(html.UnescapeString(fm[1]))
	if _, err := s.req("GET", iframe, nil, map[string]string{"Referer": gooSite + "/"}); err != nil {
		return "", err
	}
	pl, err := s.req("POST", iframe, url.Values{"qdfx": {"1"}},
		map[string]string{"Referer": iframe, "Origin": gooWootly})
	if err != nil {
		return "", err
	}
	vd, tk := reGooVd.FindStringSubmatch(pl), reGooTk.FindStringSubmatch(pl)
	if vd == nil || tk == nil {
		return "", errors.New("goojara: video tokens not found")
	}
	grab, err := s.req("GET", gooWootly+"/grabm?"+url.Values{"t": {tk[1]}, "id": {vd[1]}}.Encode(),
		nil, map[string]string{"Referer": iframe})
	if err != nil {
		return "", err
	}
	su := strings.TrimSpace(grab)
	if !strings.HasPrefix(su, "http://") && !strings.HasPrefix(su, "https://") {
		return "", errors.New("goojara: unexpected stream answer")
	}
	return su, nil
}

type gooEntry struct {
	url string
	at  time.Time
}

// gooFlight is one resolve in progress. Everyone who asks for the same video meanwhile
// waits for it instead of starting their own.
type gooFlight struct {
	done chan struct{}
	url  string
	err  error
}

const gooURLTTL = 25 * time.Minute

var (
	gooMu     sync.Mutex
	gooCache  = map[string]gooEntry{}
	gooFlying = map[string]*gooFlight{}

	// Goojara links are looked up one at a time with a short pause between them,
	// because many lookups at the same moment get blocked.
	gooResolveMu   sync.Mutex
	gooLastResolve time.Time
)

func gooStreamURL(code string, fresh bool) (string, error) {
	if !reGooMovie.MatchString(code) {
		return "", errors.New("bad Goojara id")
	}
	gooMu.Lock()
	if e, ok := gooCache[code]; ok && !fresh && time.Since(e.at) < gooURLTTL {
		gooMu.Unlock()
		return e.url, nil
	}
	if f, ok := gooFlying[code]; ok {
		gooMu.Unlock()
		<-f.done
		return f.url, f.err
	}
	f := &gooFlight{done: make(chan struct{})}
	gooFlying[code] = f
	gooMu.Unlock()

	var u string
	var err error
	gooResolveMu.Lock()
	for try := 0; try < 4; try++ {
		if wait := time.Until(gooLastResolve.Add(1500 * time.Millisecond)); wait > 0 {
			time.Sleep(wait)
		}
		u, err = gooResolveStream(code)
		gooLastResolve = time.Now()
		if err == nil {
			break
		}
		time.Sleep(time.Duration(try+1) * 1500 * time.Millisecond)
	}
	gooResolveMu.Unlock()

	gooMu.Lock()
	if err == nil {
		if len(gooCache) > 100 {
			gooCache = map[string]gooEntry{}
		}
		gooCache[code] = gooEntry{u, time.Now()}
	}
	delete(gooFlying, code)
	gooMu.Unlock()
	f.url, f.err = u, err
	close(f.done)
	return u, err
}

// ---------- handlers ----------

func handleGooSearch(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	year, _ := strconv.Atoi(r.URL.Query().Get("year"))
	if title == "" {
		writeJSON(w, 200, map[string]any{"items": []gooItem{}})
		return
	}
	all, err := gooSearch(title)
	if err != nil {
		httpErr(w, 502, err.Error())
		return
	}
	tw := words(title)
	type ranked struct {
		it    gooItem
		score int
	}
	var list []ranked
	for _, it := range all {
		if !titleMatches(tw, it.Title) {
			continue
		}
		score := 0
		if strings.Join(words(it.Title), " ") == strings.Join(tw, " ") {
			score += 100
		}
		if y, e := strconv.Atoi(it.Year); e == nil && year != 0 {
			d := y - year
			if d < 0 {
				d = -d
			}
			if d > 1 {
				continue // a different film or remake
			}
			if d == 0 {
				score += 20
			}
		}
		list = append(list, ranked{it, score})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
	out := []gooItem{}
	for i, x := range list {
		if i >= 10 {
			break
		}
		out = append(out, x.it)
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func handleGooInfo(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	for attempt := 0; attempt < 2; attempt++ {
		u, err := gooStreamURL(id, attempt == 1)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		rq, err := http.NewRequestWithContext(r.Context(), "GET", u, nil)
		if err != nil {
			httpErr(w, 502, err.Error())
			return
		}
		rq.Header.Set("User-Agent", gooUA)
		rq.Header.Set("Referer", gooWootly+"/")
		rq.Header.Set("Accept-Encoding", "identity")
		rq.Header.Set("Range", "bytes=0-0")
		resp, err := mediaClient.Do(rq)
		if err != nil {
			httpErr(w, 502, "upstream error: "+err.Error())
			return
		}
		status, total := resp.StatusCode, biliTotalOf(resp)
		resp.Body.Close()
		if (status == 403 || status == 410) && attempt == 0 {
			continue
		}
		if status != 200 && status != 206 {
			httpErr(w, 502, fmt.Sprintf("Goojara file answered %d", status))
			return
		}
		sz := 0.0
		if total > 0 {
			sz = float64(total) / 1048576
		}
		writeJSON(w, 200, map[string]any{"ok": true, "sizeMB": sz})
		return
	}
	httpErr(w, 502, "The Goojara link was refused and refreshing it failed.")
}

func handleGooStream(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	id := qv.Get("id")
	lastErr := "unknown error"
	fresh := false // only true after the file host refused the old link
	for attempt := 0; attempt < 3; attempt++ {
		if r.Context().Err() != nil {
			return
		}
		if attempt > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Duration(attempt) * 400 * time.Millisecond):
			}
		}
		u, err := gooStreamURL(id, fresh)
		fresh = false
		if err != nil {
			lastErr = err.Error()
			continue
		}
		rq, err := http.NewRequestWithContext(r.Context(), "GET", u, nil)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		rq.Header.Set("User-Agent", gooUA)
		rq.Header.Set("Referer", gooWootly+"/")
		rq.Header.Set("Accept-Encoding", "identity")
		if rg := r.Header.Get("Range"); rg != "" {
			rq.Header.Set("Range", rg)
		}
		resp, err := mediaClient.Do(rq)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			lastErr = "upstream error: " + err.Error() // a network blip: retry the same link
			continue
		}
		if resp.StatusCode == 403 || resp.StatusCode == 404 || resp.StatusCode == 410 {
			fresh = true // the link expired: resolve a new one on the next try
			lastErr = fmt.Sprintf("Goojara file answered %d", resp.StatusCode)
			resp.Body.Close()
			continue
		}
		if resp.StatusCode != 200 && resp.StatusCode != 206 && resp.StatusCode != 416 {
			lastErr = fmt.Sprintf("Goojara file answered %d", resp.StatusCode)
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
		ct := resp.Header.Get("Content-Type")
		if ct == "" || strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "binary/") {
			ct = "video/mp4"
		}
		h.Set("Content-Type", ct)
		if qv.Get("dl") == "1" {
			name := safeName(qv.Get("title"))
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
	httpErr(w, 502, "The Goojara link failed even after refreshing it: "+lastErr)
}

// ---------- saving to the library (called from mbRun) ----------

var errGooExpired = errors.New("the download link expired")

// At most two Goojara files download at once; the others wait in the queue.
var gooDlSem = make(chan struct{}, 2)

func (a *app) gooFetch(ctx context.Context, job *mbJob) (string, error) {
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

	// Wait for a free Goojara slot (shown as "Waiting for a free slot…").
	m.update(job, func(j *mbJob) {
		if !j.paused {
			j.State = "queued"
		}
	})
	select {
	case gooDlSem <- struct{}{}:
		defer func() { <-gooDlSem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	part := final + ".part"
	failures := 0
	fresh := false
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		before := partSize(part)
		err := a.gooSave(ctx, job, part, fresh)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if partSize(part) > before {
			failures = 0 // it moved forward, so this is not a real failure streak
		}
		failures++
		// Ask Goojara for a new link when the old one was refused or keeps failing.
		fresh = errors.Is(err, errGooExpired) || failures >= 2
		if failures > 40 {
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
		delay := time.Duration(failures) * 2 * time.Second
		if delay > 15*time.Second {
			delay = 15 * time.Second
		}
		if !mbSleep(ctx, delay) {
			return "", ctx.Err()
		}
	}
	if err := os.Rename(part, final); err != nil {
		return "", errors.New(friendlyWriteErr(err))
	}
	return final, nil
}

func (a *app) gooSave(ctx context.Context, job *mbJob, part string, fresh bool) error {
	u, err := gooStreamURL(job.Goo, fresh)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(30*time.Second, cancel) // no data for 30 s: drop and retry
	defer stall.Stop()

	var have int64
	if fi, e := os.Stat(part); e == nil {
		have = fi.Size()
	}
	rq, err := http.NewRequestWithContext(cctx, "GET", u, nil)
	if err != nil {
		return err
	}
	rq.Header.Set("User-Agent", gooUA)
	rq.Header.Set("Referer", gooWootly+"/")
	rq.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		rq.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := mediaClient.Do(rq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 403, 404, 410:
		return errGooExpired
	case 416:
		if cr := resp.Header.Get("Content-Range"); strings.HasPrefix(cr, "bytes */") {
			if n, e := strconv.ParseInt(strings.TrimPrefix(cr, "bytes */"), 10, 64); e == nil && n == have && have > 0 {
				return nil // already complete
			}
		}
		_ = os.Remove(part)
		return errors.New("restarting the download")
	case 200, 206:
	default:
		return fmt.Errorf("the server answered %d", resp.StatusCode)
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
		return err
	}
	defer f.Close()

	m := a.mb
	m.update(job, func(j *mbJob) {
		if !j.paused {
			j.State = "downloading"
		}
		j.Done, j.Total, j.Error = have, total, ""
	})
	buf := make([]byte, 256<<10)
	written := have
	lastTick, lastBytes := time.Now(), written
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(30 * time.Second)
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			if now := time.Now(); now.Sub(lastTick) >= 400*time.Millisecond {
				speed := float64(written-lastBytes) / now.Sub(lastTick).Seconds()
				lastTick, lastBytes = now, written
				wv := written
				m.update(job, func(j *mbJob) { j.Done, j.Speed = wv, speed })
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	wv := written
	m.update(job, func(j *mbJob) { j.Done, j.Speed = wv, 0 })
	if total > 0 && written != total {
		return fmt.Errorf("the connection ended early (%d of %d bytes)", written, total)
	}
	return nil
}


// ---------- subtitles for Goojara (it has none of its own) ----------

type gooSubEntry struct {
	data []byte
	at   time.Time
}

var (
	gooSubMu    sync.Mutex
	gooSubCache = map[string]gooSubEntry{}
	gooSubLocks sync.Map // key -> *sync.Mutex, so two requests for the same title search only once
)

func gooSubValid(data []byte) bool {
	cues := parseSubtitle(decodeText(data))
	return len(cues) >= 10 && looksEnglish(cues)
}

// gooSubFind returns English subtitle bytes for a Goojara title, remembering the answer.
func (a *app) gooSubFind(ctx context.Context, code, title, year string, se, ep int) ([]byte, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("no title to search subtitles for")
	}
	key := strings.ToLower(fmt.Sprintf("%s|%s|%s|%d|%d", code, title, strings.TrimSpace(year), se, ep))
	lk, _ := gooSubLocks.LoadOrStore(key, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	gooSubMu.Lock()
	if e, ok := gooSubCache[key]; ok && time.Since(e.at) < 6*time.Hour && (e.data != nil || time.Since(e.at) < 3*time.Minute) {
		gooSubMu.Unlock()
		if e.data == nil {
			return nil, errors.New("no subtitles found online for this title")
		}
		return e.data, nil
	}
	gooSubMu.Unlock()

	// The search runs on its own clock, so it still finishes and is remembered
	// even if the player stops waiting for this request.
	sctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	data := a.gooSubSearch(sctx, code, title, year, se, ep)
	cancel()
	if ctx.Err() != nil && data == nil {
		return nil, ctx.Err()
	}
	gooSubMu.Lock()
	if len(gooSubCache) > 200 {
		gooSubCache = map[string]gooSubEntry{}
	}
	gooSubCache[key] = gooSubEntry{data, time.Now()}
	gooSubMu.Unlock()
	if data == nil {
		return nil, errors.New("no subtitles found online for this title")
	}
	return data, nil
}

// gooSubSearch tries SubtitleCat first (no quota), then your OpenSubtitles keys.
// gooMovieHash computes the OpenSubtitles hash of the exact file Goojara serves,
// reading only its first and last 64 KB. Returns "" if that is not possible.
func gooMovieHash(ctx context.Context, code string) string {
	u, err := gooStreamURL(code, false)
	if err != nil {
		return ""
	}
	const chunk = 65536
	read := func(rng string) ([]byte, int64) {
		rq, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil, -1
		}
		rq.Header.Set("User-Agent", gooUA)
		rq.Header.Set("Referer", gooWootly+"/")
		rq.Header.Set("Accept-Encoding", "identity")
		rq.Header.Set("Range", rng)
		resp, err := mediaClient.Do(rq)
		if err != nil {
			return nil, -1
		}
		defer resp.Body.Close()
		if resp.StatusCode != 206 {
			return nil, -1
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, chunk))
		if err != nil || len(b) != chunk {
			return nil, -1
		}
		return b, biliTotalOf(resp)
	}
	head, size := read(fmt.Sprintf("bytes=0-%d", chunk-1))
	if head == nil || size < 2*chunk {
		return ""
	}
	tail, _ := read(fmt.Sprintf("bytes=%d-%d", size-chunk, size-1))
	if tail == nil {
		return ""
	}
	return fmt.Sprintf("%016x", uint64(size)+sumUint64LE(head)+sumUint64LE(tail))
}

func (a *app) gooSubSearch(ctx context.Context, code, title, year string, se, ep int) []byte {
	yr, _ := strconv.Atoi(strings.TrimSpace(year))
	tw := words(title)
	isEp := se > 0 && ep > 0
	keys := a.store.Get().OpenSubtitlesKeys

	// 1. Exact match: a subtitle OpenSubtitles made for this very file.
	if len(keys) > 0 && code != "" {
		if h := gooMovieHash(ctx, code); h != "" {
			if res, err := a.subFetch.searchByHashWithKeys(keys, h, se, ep, isEp); err == nil {
				if best := pickBestHashMatch(res); best != nil {
					if data, err := a.subFetch.downloadWithKeys(keys, best.fileID); err == nil && gooSubValid(data) {
						return data
					}
				}
			}
		}
	}

	fits := func(t string) bool {
		mi := analyze(t)
		if isEp {
			return mi.HasEp && mi.Season == se && mi.Episode == ep && titleMatches(tw, t)
		}
		if mi.Year != 0 && yr != 0 && mi.Year != yr {
			return false
		}
		return titleMatches(tw, t)
	}

	var queries []string
	if isEp {
		queries = []string{fmt.Sprintf("%s S%02dE%02d", title, se, ep), title}
	} else {
		queries = []string{title}
		if yr != 0 {
			queries = append(queries, fmt.Sprintf("%s %d", title, yr))
		}
	}
	var cands []scCandidate
	seen := map[string]bool{}
	for _, q := range queries {
		if ctx.Err() != nil {
			return nil
		}
		res, err := scSearch(q)
		if err != nil {
			continue
		}
		for _, c := range res {
			if seen[c.pageURL] || !fits(c.title) {
				continue
			}
			seen[c.pageURL] = true
			cands = append(cands, c)
		}
		if len(cands) > 0 {
			break
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].thumbsUp != cands[j].thumbsUp {
			return cands[i].thumbsUp
		}
		return cands[i].downloads > cands[j].downloads
	})
	for i, c := range cands {
		if i >= 4 || ctx.Err() != nil {
			break
		}
		if data, err := scFetchSRT(c.pageURL); err == nil && gooSubValid(data) {
			return data
		}
	}

	if len(keys) == 0 || ctx.Err() != nil {
		return nil
	}
	res, err := a.subFetch.searchWithKeys(keys, title, se, ep, isEp)
	if err != nil {
		return nil
	}
	best := pickBestSub(res, tw, yr)
	if best == nil {
		for i := range res {
			r := &res[i]
			if r.lang != "en" || r.bad || !titleMatches(tw, r.movieTitle) {
				continue
			}
			if !r.isEpisode && yr != 0 && r.year != 0 && r.year != yr {
				continue
			}
			if best == nil || r.downloads > best.downloads {
				best = r
			}
		}
	}
	if best == nil {
		return nil
	}
	data, err := a.subFetch.downloadWithKeys(keys, best.fileID)
	if err != nil || !gooSubValid(data) {
		return nil
	}
	return data
}

// handleGooSub serves the subtitle as WebVTT for playing, or as .srt with raw=1.
func (a *app) handleGooSub(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	data, err := a.gooSubFind(r.Context(), qv.Get("id"), qv.Get("title"), qv.Get("year"), intParam(r, "se", 0), intParam(r, "ep", 0))
	if err != nil {
		httpErr(w, 404, err.Error())
		return
	}
	cues := parseSubtitle(decodeText(data))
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

// gooSaveSub saves the English subtitle next to a downloaded Goojara file.
func (a *app) gooSaveSub(ctx context.Context, job *mbJob, final string) bool {
	data, err := a.gooSubFind(ctx, job.Goo, job.Title, job.Year, job.Se, job.Ep)
	if err != nil {
		return false
	}
	cues := parseSubtitle(decodeText(data))
	if len(cues) == 0 {
		return false
	}
	var sb strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&sb, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
	}
	base := strings.TrimSuffix(final, filepath.Ext(final))
	return os.WriteFile(base+".en.srt", []byte(sb.String()), 0o660) == nil
}
