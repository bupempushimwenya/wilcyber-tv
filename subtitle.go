package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"sort"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// subCue is one line of subtitle text with its start and end time in seconds.
type subCue struct {
	S float64 `json:"s"`
	E float64 `json:"e"`
	T string  `json:"t"`
}

const maxSubtitleBytes = 20 << 20

var (
	reHTMLTag = regexp.MustCompile(`<[^>]+>`)
	reASSTag  = regexp.MustCompile(`\{[^}]*\}`)
)

// cp1252High maps bytes 0x80 to 0x9F in Windows-1252 to Unicode.
var cp1252High = [32]rune{
	0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
	0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
}

// loadCues reads a subtitle file and returns its cues sorted by start time.
func loadCues(path string) ([]subCue, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxSubtitleBytes {
		return nil, fmt.Errorf("subtitle file is larger than %d MB", maxSubtitleBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cues := parseSubtitle(decodeText(data))
	sort.SliceStable(cues, func(i, j int) bool { return cues[i].S < cues[j].S })
	return cues, nil
}

// decodeText turns raw file bytes into a string. It handles BOMs, UTF-16 and Windows-1252.
func decodeText(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:])
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return decodeUTF16(b[2:], false)
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return decodeUTF16(b[2:], true)
	case looksUTF16LE(b):
		return decodeUTF16(b, false)
	case utf8.Valid(b):
		return string(b)
	default:
		return decodeWindows1252(b)
	}
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// looksUTF16LE is true when at least half of the odd-position bytes are zero, which
// is what UTF-16 text without a BOM looks like for Latin characters.
func looksUTF16LE(b []byte) bool {
	n := len(b)
	if n > 400 {
		n = 400
	}
	odd := n / 2
	if odd < 2 {
		return false
	}
	zeros := 0
	for i := 1; i < n; i += 2 {
		if b[i] == 0 {
			zeros++
		}
	}
	return zeros*2 >= odd
}

func decodeWindows1252(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		if c >= 0x80 && c <= 0x9F {
			sb.WriteRune(cp1252High[c-0x80])
		} else {
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

// parseSubtitle detects ASS/SSA by content, and treats everything else as SRT or WebVTT.
func parseSubtitle(text string) []subCue {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if strings.Contains(text, "[Events]") || strings.Contains(text, "Dialogue:") {
		return parseASS(text)
	}
	return parseTimed(text)
}

// parseTimed reads SRT and WebVTT. Both use "start --> end" lines followed by text.
func parseTimed(text string) []subCue {
	lines := strings.Split(text, "\n")
	var cues []subCue
	for i := 0; i < len(lines); i++ {
		if !strings.Contains(lines[i], "-->") {
			continue
		}
		start, end, ok := parseTimingLine(lines[i])
		if !ok {
			continue
		}
		var body []string
		for i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
			i++
			body = append(body, lines[i])
		}
		if t := cleanTimedText(strings.Join(body, "\n")); t != "" {
			// Broken end times (before the start, or absurdly long) keep the
			// correct start but get a sane length.
			if end <= start || end-start > 15 {
				end = start + 4
			}
			cues = append(cues, subCue{S: start, E: end, T: t})
		}
	}
	return cues
}

func parseTimingLine(line string) (float64, float64, bool) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, ok1 := parseTimestamp(parts[0])
	fields := strings.Fields(parts[1])
	if len(fields) == 0 {
		return 0, 0, false
	}
	end, ok2 := parseTimestamp(fields[0])
	return start, end, ok1 && ok2
}

// parseTimestamp reads 00:01:02,500, 00:01:02.500 or 01:02.500 and returns seconds.
func parseTimestamp(s string) (float64, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, ",", "."))
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	total := 0.0
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || !(v >= 0) {
			return 0, false
		}
		total = total*60 + v
	}
	return total, true
}

// parseASS reads the Dialogue lines of the [Events] section, using the Format line for column order.
func parseASS(text string) []subCue {
	startIdx, endIdx, textIdx, count := 1, 2, 9, 10
	inEvents := false
	var cues []subCue

	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			inEvents = strings.EqualFold(line, "[Events]")
			continue
		}
		if !inEvents {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "format:") {
			cols := strings.Split(line[len("format:"):], ",")
			for i, c := range cols {
				switch strings.ToLower(strings.TrimSpace(c)) {
				case "start":
					startIdx = i
				case "end":
					endIdx = i
				case "text":
					textIdx = i
				}
			}
			count = len(cols)
			continue
		}
		if !strings.HasPrefix(lower, "dialogue:") {
			continue
		}
		parts := strings.SplitN(line[len("dialogue:"):], ",", count)
		if len(parts) < count {
			continue
		}
		start, ok1 := parseTimestamp(parts[startIdx])
		end, ok2 := parseTimestamp(parts[endIdx])
		if !ok1 || !ok2 {
			continue
		}
		t := cleanASSText(parts[textIdx])
		if t != "" {
			cues = append(cues, subCue{S: start, E: end, T: t})
		}
	}
	return cues
}

func cleanASSText(t string) string {
	t = strings.ReplaceAll(t, `\N`, "\n")
	t = strings.ReplaceAll(t, `\n`, "\n")
	t = strings.ReplaceAll(t, `\h`, " ")
	t = reASSTag.ReplaceAllString(t, "")
	return cleanTimedText(t)
}

// cleanTimedText removes styling tags, decodes HTML entities and drops empty lines.
func cleanTimedText(t string) string {
	t = reASSTag.ReplaceAllString(t, "")
	t = reHTMLTag.ReplaceAllString(t, "")
	t = html.UnescapeString(t)
	var keep []string
	for _, l := range strings.Split(t, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

const osBaseURL = "https://api.opensubtitles.com/api/v1"

type keyQuota struct {
	Remaining int    `json:"remaining"`
	Message   string `json:"message"`
	CheckedAt int64  `json:"checkedAt"`
}

type subFetcher struct {
	mu        sync.Mutex
	triedPath string
	quotaPath string
	tried     map[string]int64
	quota     map[string]keyQuota // key -> last known quota, keyed by a short hash of the key
}

func newSubFetcher(stateDir string) *subFetcher {
	f := &subFetcher{
		triedPath: filepath.Join(stateDir, "subfetch.json"),
		quotaPath: filepath.Join(stateDir, "subquota.json"),
		tried:     map[string]int64{},
		quota:     map[string]keyQuota{},
	}
	if data, err := os.ReadFile(f.triedPath); err == nil {
		_ = json.Unmarshal(data, &f.tried)
	}
	if data, err := os.ReadFile(f.quotaPath); err == nil {
		_ = json.Unmarshal(data, &f.quota)
	}
	return f
}

func (f *subFetcher) saveTried() {
	if data, err := json.Marshal(f.tried); err == nil {
		_ = os.WriteFile(f.triedPath, data, 0o640)
	}
}

func (f *subFetcher) saveQuota() {
	if data, err := json.Marshal(f.quota); err == nil {
		_ = os.WriteFile(f.quotaPath, data, 0o640)
	}
}

func (f *subFetcher) shouldTry(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Wait 6 hours before retrying a video that was searched and not found.
	// Network failures are unmarked right away, so they retry on the next scan.
	return time.Now().Unix()-f.tried[id] > 6*60*60
}

func (f *subFetcher) markTried(id string) {
	f.mu.Lock()
	f.tried[id] = time.Now().Unix()
	f.saveTried()
	f.mu.Unlock()
}

func (f *subFetcher) unmarkTried(id string) {
	f.mu.Lock()
	delete(f.tried, id)
	f.saveTried()
	f.mu.Unlock()
}

func keyLabel(key string) string {
	if len(key) <= 8 {
		return key
	}
	return key[:4] + "..." + key[len(key)-4:]
}

func (f *subFetcher) recordQuota(key string, remaining int, message string) {
	f.mu.Lock()
	f.quota[keyLabel(key)] = keyQuota{Remaining: remaining, Message: message, CheckedAt: time.Now().Unix()}
	f.saveQuota()
	f.mu.Unlock()
}

// QuotaStatus returns each configured key's last known remaining downloads, for display in Settings.
func (f *subFetcher) QuotaStatus(keys []string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		label := keyLabel(k)
		q, ok := f.quota[label]
		entry := map[string]any{"key": label}
		if ok {
			entry["remaining"] = q.Remaining
			entry["message"] = q.Message
			entry["checkedAt"] = q.CheckedAt
		} else {
			entry["remaining"] = nil
			entry["message"] = "not used yet"
		}
		out = append(out, entry)
	}
	return out
}


// hasManualChoice is true only when you turned subtitles off or picked a subtitle that
// still exists. A choice pointing at a deleted file no longer counts, so the video gets fetched again.
func (a *app) hasManualChoice(snap *snapshot, id string) bool {
	vs := a.state.Get(id)
	if vs.Sub == "none" {
		return true
	}
	return vs.Sub != "" && snap.subByID[vs.Sub] != nil
}
// fetchMissingSubtitles looks for videos with no subtitle, or only a guessed one, and
// tries to download a matching English subtitle. Runs in the background; a failure here
// just leaves the video as it was rather than attaching something wrong.
func (a *app) fetchMissingSubtitles() {
	keys := a.store.Get().OpenSubtitlesKeys
	snap := a.current()
	if snap == nil {
		return
	}
	// Only videos with no subtitle, or only a weak guess, and never one you chose or turned off.
	var todo []*Video
	for _, v := range snap.Videos {
		if a.hasManualChoice(snap, v.ID) {
			continue
		}
		if v.auto.sub != nil && !v.auto.guess {
			continue
		}
		if !a.subFetch.shouldTry(v.ID) {
			continue
		}
		todo = append(todo, v)
	}
	if len(todo) == 0 {
		return
	}

	// Three videos are fetched at the same time.
	jobs := make(chan *Video)
	var wg sync.WaitGroup
	var mu sync.Mutex
	found := false
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for v := range jobs {
				a.subFetch.markTried(v.ID)
				err := a.subFetch.tryBest(v, keys, a.uploadDir)
				if err == nil {
					mu.Lock()
					found = true
					mu.Unlock()
					log.Printf("subtitle downloaded: %s", v.Name)
					continue
				}
				msg := err.Error()
				definitive := strings.Contains(msg, "no confidently") ||
					strings.Contains(msg, "does not fit") ||
					strings.Contains(msg, "too few")
				if !definitive {
					a.subFetch.unmarkTried(v.ID) // network or server trouble: retry next scan
				}
				log.Printf("subtitle fetch %s: %v", v.Name, err)
			}
		}()
	}
	for _, v := range todo {
		jobs <- v
	}
	close(jobs)
	wg.Wait()
	if found {
		a.rebuild()
		go a.presyncFetched()
	}
}

func (f *subFetcher) tryDownload(v *Video, keys []string, uploadDir string) error {
	name := safeBase(v.Name) + ".opensubtitles." + v.ID + ".srt"
	final := filepath.Join(uploadDir, name)
	isEpisode := v.Kind == "episode"

	// First choice: exact file-hash match. Timing is already correct for this rip,
	// so it is saved without alignment.
	if hash, err := computeMovieHash(v.Path); err == nil {
		if results, err := f.searchByHashWithKeys(keys, hash, v.Season, v.Episode, isEpisode); err == nil {
			if best := pickBestHashMatch(results); best != nil {
				data, err := f.downloadWithKeys(keys, best.fileID)
				if err == nil {
					if err := f.saveChecked(v, data, final, true); err == nil {
						return nil
					}
				} else if isQuotaOrAuthErr(err) {
					return err
				}
			}
		}
	}

	// Fallback: title search on OpenSubtitles. The result may be timed for another
	// release, so it must pass a length check and is then aligned at playback.
	query := v.Group
	if v.Kind == "movie" {
		query = v.Title
	}
	titleWords := words(query)
	results, err := f.searchWithKeys(keys, query, v.Season, v.Episode, isEpisode)
	if err != nil {
		// OpenSubtitles is out of quota or rejected. SubtitleCat needs no key.
		if scErr := f.trySubtitleCat(v, uploadDir); scErr == nil {
			return nil
		} else {
			log.Printf("subtitlecat %s: %v", v.Name, scErr)
		}
		return err
	}
	best := pickBestSub(results, titleWords, v.Year)
	if best == nil {
		log.Printf("subtitle search %q returned %d results:", query, len(results))
		for i, r := range results {
			if i >= 5 {
				break
			}
			log.Printf("  candidate: %q year=%d lang=%s downloads=%d bad=%v", r.movieTitle, r.year, r.lang, r.downloads, r.bad)
		}
		// No confident OpenSubtitles match: try SubtitleCat before giving up.
		scErr := f.trySubtitleCat(v, uploadDir)
		if scErr == nil {
			return nil
		}
		log.Printf("subtitlecat %s: %v", v.Name, scErr)
		return scErr
	}
	data, err := f.downloadWithKeys(keys, best.fileID)
	if err != nil {
		return err
	}
	return f.saveChecked(v, data, final, false)
}

// saveChecked rejects unusable subtitles, saves the rest, and for non-exact matches
// aligns them to the video's audio so the timing is right.
func (f *subFetcher) saveChecked(v *Video, data []byte, final string, exact bool) error {
	cues := parseSubtitle(decodeText(data))
	if len(cues) < 30 {
		return fmt.Errorf("subtitle has too few readable lines")
	}
	if !exact {
		last := 0.0
		for _, c := range cues {
			if c.E > last {
				last = c.E
			}
		}
		dur := videoDuration(v.Path)
		if dur <= 0 {
			return fmt.Errorf("subtitle length does not fit this video: video duration unknown")
		}
		if last > dur*1.10 || last < dur*0.5 {
			return fmt.Errorf("subtitle length does not fit this video")
		}
	}
	if err := os.WriteFile(final, data, 0o640); err != nil {
		return err
	}
	return nil
}

// ffsubsyncFile aligns an .srt to the video's speech using ffsubsync and replaces the
// file only if the result is usable. If ffsubsync is missing the file is left as saved.
func ffsubsyncFile(videoPath, srtPath string) error {
	bin := findBin("ffsubsync")
	if !strings.ContainsRune(bin, filepath.Separator) {
		return fmt.Errorf("ffsubsync is not installed; subtitle left unaligned")
	}
	tmp := filepath.Join(os.TempDir(), "ffsub-"+filepath.Base(srtPath))
	defer os.Remove(tmp)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, videoPath, "-i", srtPath, "-o", tmp, "--max-offset-seconds", "180")
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffsubsync failed: %v %s", err, msg)
	}
	data, err := os.ReadFile(tmp)
	if err != nil || len(parseSubtitle(decodeText(data))) < 30 {
		return fmt.Errorf("ffsubsync output was not usable")
	}
	return os.WriteFile(srtPath, data, 0o640)
}

// computeMovieHash implements OpenSubtitles' own hash algorithm: file size plus a
// checksum of the first and last 64KB, summed as little-endian uint64 words. Matching
// on this identifies the exact video rip, rather than guessing from its title.
func computeMovieHash(path string) (string, error) {
	const chunkSize = 65536
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()
	if size < chunkSize {
		return "", fmt.Errorf("file too small for hash matching")
	}
	buf := make([]byte, chunkSize)
	hash := uint64(size)
	if _, err := file.ReadAt(buf, 0); err != nil {
		return "", err
	}
	hash += sumUint64LE(buf)
	if _, err := file.ReadAt(buf, size-chunkSize); err != nil {
		return "", err
	}
	hash += sumUint64LE(buf)
	return fmt.Sprintf("%016x", hash), nil
}

func sumUint64LE(buf []byte) uint64 {
	var sum uint64
	for i := 0; i+8 <= len(buf); i += 8 {
		sum += binary.LittleEndian.Uint64(buf[i : i+8])
	}
	return sum
}

type osResult struct {
	fileID     int
	lang       string
	downloads  int
	movieTitle string
	release    string
	year       int
	hashMatch  bool
	bad        bool
	isEpisode  bool
	season     int
	episode    int
}

func (f *subFetcher) searchWithKeys(keys []string, query string, season, episode int, isEpisode bool) ([]osResult, error) {
	var lastErr error
	for _, key := range keys {
		res, err := f.osSearch(key, query, season, episode, isEpisode)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !isQuotaOrAuthErr(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (f *subFetcher) osSearch(key, query string, season, episode int, isEpisode bool) ([]osResult, error) {
	u := osBaseURL + "/subtitles?languages=en&query=" + url.QueryEscape(query)
	if isEpisode {
		u += fmt.Sprintf("&season_number=%d&episode_number=%d", season, episode)
	}
	return f.doSearch(key, u, isEpisode)
}

func (f *subFetcher) searchByHashWithKeys(keys []string, hash string, season, episode int, isEpisode bool) ([]osResult, error) {
	var lastErr error
	for _, key := range keys {
		res, err := f.osSearchByHash(key, hash, season, episode, isEpisode)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !isQuotaOrAuthErr(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (f *subFetcher) osSearchByHash(key, hash string, season, episode int, isEpisode bool) ([]osResult, error) {
	u := osBaseURL + "/subtitles?languages=en&moviehash=" + url.QueryEscape(hash)
	if isEpisode {
		u += fmt.Sprintf("&season_number=%d&episode_number=%d", season, episode)
	}
	return f.doSearch(key, u, isEpisode)
}

// doSearch runs a GET against the /subtitles endpoint and parses the response into
// osResults. It's shared by title search and hash search, which only differ in the
// query string they build.
func (f *subFetcher) doSearch(key, u string, isEpisode bool) ([]osResult, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Api-Key", key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TVPlayer v1.0")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 || resp.StatusCode == 402 {
		f.recordQuota(key, 0, "quota or auth error on search")
		return nil, fmt.Errorf("quota or auth error: %d", resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("search failed: %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Attributes struct {
				Release           string `json:"release"`
				Language          string `json:"language"`
				DownloadCount     int    `json:"download_count"`
				MovieHashMatch    bool   `json:"moviehash_match"`
				AITranslated      bool   `json:"ai_translated"`
				MachineTranslated bool   `json:"machine_translated"`
				ForeignPartsOnly  bool   `json:"foreign_parts_only"`
				FeatureDetails    struct {
					Title       string `json:"title"`
					MovieName   string `json:"movie_name"`
					ParentTitle string `json:"parent_title"`
					Year        int    `json:"year"`
					Season      int    `json:"season_number"`
					Episode     int    `json:"episode_number"`
				} `json:"feature_details"`
				Files []struct {
					FileID int `json:"file_id"`
				} `json:"files"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	var out []osResult
	for _, d := range parsed.Data {
		if len(d.Attributes.Files) == 0 {
			continue
		}
		fd := d.Attributes.FeatureDetails
		title := fd.Title
		if isEpisode && fd.ParentTitle != "" {
			title = fd.ParentTitle
		}
		if title == "" {
			title = fd.MovieName
		}
		at := d.Attributes
		out = append(out, osResult{
			fileID:     at.Files[0].FileID,
			lang:       at.Language,
			downloads:  at.DownloadCount,
			movieTitle: title,
			release:    at.Release,
			year:       fd.Year,
			hashMatch:  at.MovieHashMatch,
			bad:        at.AITranslated || at.MachineTranslated || at.ForeignPartsOnly,
			isEpisode:  isEpisode,
			season:     fd.Season,
			episode:    fd.Episode,
		})
	}
	return out, nil
}

// pickBestHashMatch trusts only results OpenSubtitles itself confirms as an exact
// hash match (moviehash_match), since that means the subtitle was made for this
// precise file rather than just a same-named release.
func pickBestHashMatch(results []osResult) *osResult {
	var best *osResult
	for i := range results {
		r := &results[i]
		if r.lang != "en" || !r.hashMatch || r.bad {
			continue
		}
		if best == nil || r.downloads > best.downloads {
			best = r
		}
	}
	return best
}

// titleMatches guards against results mistagged on OpenSubtitles' own database (the Moana
// search that returned "Fifty Shades of Grey" is exactly the case this blocks). It requires
// a meaningful overlap between the video's own title words and the subtitle's reported title.
func titleMatches(videoTitleWords []string, subTitle string) bool {
	if subTitle == "" || len(videoTitleWords) == 0 {
		return false
	}
	subWords := words(subTitle)
	if len(subWords) == 0 {
		return false
	}
	subSet := map[string]bool{}
	for _, w := range subWords {
		subSet[w] = true
	}
	hits := 0
	for _, w := range videoTitleWords {
		if len(w) < 3 {
			continue // skip short connector words like "of", "the"
		}
		if subSet[w] {
			hits++
		}
	}
	significant := 0
	for _, w := range videoTitleWords {
		if len(w) >= 3 {
			significant++
		}
	}
	if significant == 0 {
		return strings.EqualFold(strings.Join(videoTitleWords, " "), strings.Join(subWords, " "))
	}
	// Every significant word in the video's title must appear in the subtitle's title.
	return hits == significant
}

// minDownloadsToTrust filters out obscure, low-trust uploads that happen to pass the
// title-word check but are more likely to be mislabeled, low-quality, or the wrong cut/edit.
const minDownloadsToTrust = 20

// pickBestSub requires three independent signals to agree before trusting a result:
// the reported title must overlap the video's own title, the release year must match
// (when both are known), and the upload must have enough downloads to be trustworthy.
// Any one of these failing is enough to skip a candidate rather than risk a wrong subtitle.
func pickBestSub(results []osResult, videoTitleWords []string, videoYear int) *osResult {
	var best *osResult
	for i := range results {
		r := &results[i]
		if r.lang != "en" || r.bad {
			continue
		}
		if !titleMatches(videoTitleWords, r.movieTitle) {
			continue // the reported title doesn't match the video's own title closely enough
		}
		// Episode years are per-episode on OpenSubtitles, so only compare years for movies.
		if !r.isEpisode && videoYear != 0 && r.year != 0 && r.year != videoYear {
			continue // different release year: almost certainly a different film/remake
		}
		if r.downloads < minDownloadsToTrust {
			continue // too few downloads to trust the upload's own quality/labeling
		}
		if best == nil || r.downloads > best.downloads {
			best = r
		}
	}
	return best
}

func (f *subFetcher) downloadWithKeys(keys []string, fileID int) ([]byte, error) {
	var lastErr error
	for _, key := range keys {
		data, err := f.osDownload(key, fileID)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !isQuotaOrAuthErr(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (f *subFetcher) osDownload(key string, fileID int) ([]byte, error) {
	body, _ := json.Marshal(map[string]int{"file_id": fileID})
	req, err := http.NewRequest("POST", osBaseURL+"/download", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Api-Key", key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "TVPlayer v1.0")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429 || resp.StatusCode == 402 || resp.StatusCode == 406 {
		qmsg := "quota or auth error on download"
		var qe struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(respBody, &qe) == nil && qe.Message != "" {
			qmsg = qe.Message
		}
		f.recordQuota(key, 0, qmsg)
		return nil, fmt.Errorf("quota or auth error: %d", resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download request failed: %d", resp.StatusCode)
	}
	var parsed struct {
		Link      string `json:"link"`
		Remaining int    `json:"remaining"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil || parsed.Link == "" {
		return nil, fmt.Errorf("no download link returned")
	}
	f.recordQuota(key, parsed.Remaining, parsed.Message)
	fileResp, err := http.Get(parsed.Link)
	if err != nil {
		return nil, err
	}
	defer fileResp.Body.Close()
	if fileResp.StatusCode != 200 {
		return nil, fmt.Errorf("file download failed: %d", fileResp.StatusCode)
	}
	return io.ReadAll(fileResp.Body)
}

func isQuotaOrAuthErr(err error) bool {
	return strings.Contains(err.Error(), "quota or auth error")
}





var (
	syncMu     sync.Mutex
	syncActive = map[string]bool{}
	syncFailed = map[string]time.Time{}
	syncSem    = make(chan struct{}, 1) // one alignment at a time
)

// syncedPath is where the aligned copy of a subtitle is kept. The key includes the
// subtitle file's size and time, so a replaced subtitle is aligned again.
func (a *app) syncedPath(v *Video, s *Subtitle) string {
	tag := "0"
	if fi, err := os.Stat(s.Path); err == nil {
		tag = fmt.Sprintf("%x-%x", fi.Size(), fi.ModTime().Unix())
	}
	return filepath.Join(filepath.Dir(a.uploadDir), "cache", "sync", v.ID+"-"+s.ID+"-"+tag+".srt")
}

// cuesFor returns the subtitle lines for a video, using the aligned copy when it
// exists. Otherwise it starts aligning in the background and returns the original now.
func (a *app) cuesFor(v *Video, s *Subtitle) ([]subCue, error) {
	if !isFetchedSub(s) {
		return loadCues(s.Path) // your own subtitles are never changed
	}
	out := a.syncedPath(v, s)
	if fileExists(out) {
		if cues, err := loadCues(out); err == nil && len(cues) > 0 {
			return cues, nil
		}
	}
	a.queueSync(v, s)
	return loadCues(s.Path)
}

// isFetchedSub is true only for subtitles this app downloaded itself.
func isFetchedSub(s *Subtitle) bool {
	return s != nil && (strings.Contains(s.Name, ".a-default.") || strings.Contains(s.Name, ".b-alt") ||
		strings.Contains(s.Name, ".uploaded.opensubtitles.") || strings.Contains(s.Name, ".uploaded.subtitlecat."))
}

// presyncFetched aligns the default downloaded subtitle of every video that has no manual choice.
func (a *app) presyncFetched() {
	snap := a.current()
	if snap == nil {
		return
	}
	for _, v := range snap.Videos {
		if a.state.Get(v.ID).Sub != "" {
			continue
		}
		if s := v.auto.sub; isFetchedSub(s) && !fileExists(a.syncedPath(v, s)) {
			a.queueSync(v, s)
		}
	}
}

func (a *app) queueSync(v *Video, s *Subtitle) {
	out := a.syncedPath(v, s)
	syncMu.Lock()
	if syncActive[out] {
		syncMu.Unlock()
		return
	}
	if t, bad := syncFailed[out]; bad && time.Since(t) < 6*time.Hour {
		syncMu.Unlock()
		return
	}
	syncActive[out] = true
	syncMu.Unlock()

	go func() {
		syncSem <- struct{}{}
		err := runSync(v.Path, s.Path, out)
		<-syncSem
		syncMu.Lock()
		delete(syncActive, out)
		if err != nil {
			syncFailed[out] = time.Now()
		}
		syncMu.Unlock()
		if err != nil {
			log.Printf("subtitle align %s: %v", v.Name, err)
		} else {
			log.Printf("subtitle aligned: %s", v.Name)
		}
	}()
}

// presyncAll aligns every video's chosen subtitle ahead of time, so playing never waits.
func (a *app) presyncAll() {
	snap := a.current()
	if snap == nil {
		return
	}
	for _, v := range snap.Videos {
		sub, off := chosenSub(snap, v, a.state.Get(v.ID))
		if sub == nil || off {
			continue
		}
		if s := snap.subByID[sub.ID]; s != nil && !fileExists(a.syncedPath(v, s)) {
			a.queueSync(v, s)
		}
	}
}

func runSync(videoPath, subPath, out string) error {
	bin := findBin("ffsubsync")
	if !strings.ContainsRune(bin, filepath.Separator) {
		return fmt.Errorf("ffsubsync is not installed")
	}
	cues, err := loadCues(subPath)
	if err != nil || len(cues) < 10 {
		return fmt.Errorf("too few readable subtitle lines")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return err
	}
	in := out + ".in.srt"
	tmp := out + ".part.srt"
	defer os.Remove(in)
	defer os.Remove(tmp)

	// Hand ffsubsync a clean .srt whatever the original format was.
	var b strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
	}
	if err := os.WriteFile(in, []byte(b.String()), 0o640); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	args := []string{videoPath, "-i", in, "-o", tmp, "--max-offset-seconds", "900", "--gss"}
	var cmd *exec.Cmd
	if n := findBin("nice"); strings.ContainsRune(n, filepath.Separator) {
		cmd = exec.CommandContext(ctx, n, append([]string{"-n", "10", bin}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffsubsync failed: %v %s", err, msg)
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	if got := parseSubtitle(decodeText(data)); len(got)*10 < len(cues)*8 {
		return fmt.Errorf("aligned result lost too many lines")
	}
	return os.Rename(tmp, out)
}





const subtitleCatBase = "https://www.subtitlecat.com/"

var (
	reSCRow     = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	reSCLink    = regexp.MustCompile(`<td><a href="(subs/[^"]+\.html)">([^<]+)</a>([^<]*)</td>`)
	reSCMetric  = regexp.MustCompile(`sub-table__metric-value">([^<]*)<`)
	reSCSrtHref = regexp.MustCompile(`href="([^"]+\.srt)"`)
	reSCLangSfx = regexp.MustCompile(`-[a-z]{2,3}(?:-[a-z]{2,4})?\.srt$`)
)

type scCandidate struct {
	pageURL   string
	title     string
	thumbsUp  bool
	downloads int
}

// parseSubtitleCatResults reads the result rows of a SubtitleCat search page.
// It drops machine translations from non-English originals, rows rated bad, and empty files.
func parseSubtitleCatResults(page string) []scCandidate {
	var out []scCandidate
	for _, rm := range reSCRow.FindAllStringSubmatch(page, -1) {
		row := rm[1]
		lm := reSCLink.FindStringSubmatch(row)
		if lm == nil {
			continue
		}
		note := strings.ToLower(lm[3])
		if strings.Contains(note, "translated from") && !strings.Contains(note, "translated from english") {
			continue
		}
		if strings.Contains(row, "Rated bad by users") {
			continue
		}
		vals := reSCMetric.FindAllStringSubmatch(row, -1)
		if len(vals) < 2 {
			continue
		}
		size := strings.Fields(vals[0][1])
		if len(size) != 2 || strings.EqualFold(size[1], "B") {
			continue // empty or tiny file
		}
		downloads, _ := strconv.Atoi(strings.TrimSpace(vals[1][1]))
		out = append(out, scCandidate{
			pageURL:   lm[1],
			title:     html.UnescapeString(lm[2]),
			thumbsUp:  strings.Contains(row, "Rated good by users"),
			downloads: downloads,
		})
	}
	return out
}

// scTitleFits checks that a SubtitleCat title is this video. Episodes must match the
// season and episode number. Movies must match the title and, when both are known, the year.
func scTitleFits(v *Video, title string) bool {
	mi := analyze(title)
	if v.Kind == "episode" {
		if !mi.HasEp || mi.Season != v.Season || mi.Episode != v.Episode {
			return false
		}
		return titleMatches(words(v.Group), title)
	}
	if mi.Year != 0 && v.Year != 0 && mi.Year != v.Year {
		return false
	}
	return titleMatches(words(v.mi.Title), title)
}

// pickSubtitleCatSRT returns the English .srt link from a subtitle page. A link with
// another language suffix such as -ar.srt is never returned.
func pickSubtitleCatSRT(pageHTML string) string {
	matches := reSCSrtHref.FindAllStringSubmatch(pageHTML, -1)
	for _, m := range matches {
		href := html.UnescapeString(m[1])
		if strings.HasSuffix(strings.ToLower(href), "-en.srt") {
			return href
		}
	}
	for _, m := range matches {
		href := html.UnescapeString(m[1])
		if !reSCLangSfx.MatchString(strings.ToLower(href)) {
			return href
		}
	}
	return ""
}

func scGet(u string) ([]byte, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("subtitlecat returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes))
}

func scSearch(query string) ([]scCandidate, error) {
	page, err := scGet(subtitleCatBase + "index.php?search=" + url.QueryEscape(query))
	if err != nil {
		return nil, err
	}
	return parseSubtitleCatResults(string(page)), nil
}

// trySubtitleCat searches SubtitleCat, tries up to three matching candidates, and saves
// the first one that passes the length check. Non-exact subtitles are aligned at playback
// by the existing cuesFor path.
func (f *subFetcher) trySubtitleCat(v *Video, uploadDir string) error {
	var queries []string
	if v.Kind == "episode" {
		queries = []string{fmt.Sprintf("%s S%02dE%02d", v.Group, v.Season, v.Episode), v.Group}
	} else {
		queries = []string{v.mi.Title}
	}

	var cands []scCandidate
	seen := map[string]bool{}
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		results, err := scSearch(q)
		if err != nil {
			return err
		}
		for _, c := range results {
			if seen[c.pageURL] || !scTitleFits(v, c.title) {
				continue
			}
			seen[c.pageURL] = true
			cands = append(cands, c)
		}
		if len(cands) > 0 {
			break
		}
	}
	if len(cands) == 0 {
		return fmt.Errorf("subtitlecat: no confidently matching subtitle found")
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].thumbsUp != cands[j].thumbsUp {
			return cands[i].thumbsUp
		}
		return cands[i].downloads > cands[j].downloads
	})

	base, err := url.Parse(subtitleCatBase)
	if err != nil {
		return err
	}
	final := filepath.Join(uploadDir, safeBase(v.Name)+".subtitlecat."+v.ID+".srt")

	var lastErr error
	for i, c := range cands {
		if i >= 3 {
			break
		}
		pageURL, err := base.Parse(c.pageURL)
		if err != nil {
			lastErr = err
			continue
		}
		page, err := scGet(pageURL.String())
		if err != nil {
			lastErr = err
			continue
		}
		srtHref := pickSubtitleCatSRT(string(page))
		if srtHref == "" {
			lastErr = fmt.Errorf("no English .srt link on the subtitle page")
			continue
		}
		srtURL, err := pageURL.Parse(srtHref)
		if err != nil {
			lastErr = err
			continue
		}
		data, err := scGet(srtURL.String())
		if err != nil {
			lastErr = err
			continue
		}
		if err := f.saveChecked(v, data, final, false); err != nil {
			log.Printf("subtitlecat rejected %q: %v", c.title, err)
			lastErr = err
			continue
		}
		log.Printf("subtitlecat matched %q (downloads %d)", c.title, c.downloads)
		return nil
	}
	return fmt.Errorf("no confidently matching subtitle found on subtitlecat: %v", lastErr)
}



// Limits for deciding whether a candidate's timing fits this video.
const (
	verifyMaxMedianShift = 180.0 // seconds the subtitle may have to move overall
	verifyMinScale       = 0.90  // frame-rate fixes are small; a larger stretch means a different cut
	verifyMaxScale       = 1.10
	verifyMaxOpenSubs    = 2 // OpenSubtitles downloads per video (each one uses daily quota)
	verifyMaxSubCat      = 3 // SubtitleCat downloads per video (no quota)
)

type verifyInput struct {
	label string
	data  []byte
	rank  int // lower wins a tie; OpenSubtitles is preferred over SubtitleCat
}

// osTitleCandidates returns the OpenSubtitles results that pass the same checks as
// pickBestSub. Candidates are ordered by how exactly the title matches, then by
// downloads only as a tie-breaker, and at most limit are returned.
func osTitleCandidates(results []osResult, v *Video, limit int) []osResult {
	qWords := words(searchTitle(v))
	var out []osResult
	for _, r := range results {
		if r.lang != "en" || r.bad {
			continue
		}
		if !titleMatches(qWords, r.movieTitle) {
			continue
		}
		if !r.isEpisode && v.Year != 0 && r.year != 0 && r.year != v.Year {
			continue
		}
		if r.isEpisode && r.season != 0 && r.episode != 0 && (r.season != v.Season || r.episode != v.Episode) {
			continue
		}
		if r.downloads < minDownloadsToTrust {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		di := len(words(out[i].movieTitle)) - len(qWords)
		dj := len(words(out[j].movieTitle)) - len(qWords)
		if di != dj {
			return di < dj
		}
		return out[i].downloads > out[j].downloads
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// scCandidatesFor searches SubtitleCat and returns the pages whose titles fit this video, best first.
func scCandidatesFor(v *Video) []scCandidate {
	var queries []string
	if v.Kind == "episode" {
		queries = []string{fmt.Sprintf("%s S%02dE%02d", v.Group, v.Season, v.Episode), v.Group}
	} else {
		queries = []string{v.mi.Title}
	}
	var cands []scCandidate
	seen := map[string]bool{}
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		results, err := scSearch(q)
		if err != nil {
			log.Printf("subtitlecat search %q: %v", q, err)
			break
		}
		log.Printf("subtitlecat search %q: %d usable rows", q, len(results))
		for _, c := range results {
			if seen[c.pageURL] {
				continue
			}
			if !scTitleFits(v, c.title) {
				log.Printf("subtitlecat skip %q: title does not match %q", c.title, v.Name)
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
	return cands
}

// scFetchSRT opens a SubtitleCat subtitle page and downloads its English .srt file.
func scFetchSRT(rel string) ([]byte, error) {
	base, err := url.Parse(subtitleCatBase)
	if err != nil {
		return nil, err
	}
	pageURL, err := base.Parse(rel)
	if err != nil {
		return nil, err
	}
	page, err := scGet(pageURL.String())
	if err != nil {
		return nil, err
	}
	href := pickSubtitleCatSRT(string(page))
	if href == "" {
		return nil, fmt.Errorf("no English .srt link on the subtitle page")
	}
	srtURL, err := pageURL.Parse(href)
	if err != nil {
		return nil, err
	}
	return scGet(srtURL.String())
}

// lengthFits rejects a subtitle whose last line is far from the video's length.
// An unknown video length is also a rejection.
func lengthFits(v *Video, cues []subCue) error {
	last := 0.0
	for _, c := range cues {
		if c.E > last {
			last = c.E
		}
	}
	dur := videoDuration(v.Path)
	if dur <= 0 {
		return fmt.Errorf("video duration unknown")
	}
	if last > dur*1.10 || last < dur*0.5 {
		return fmt.Errorf("length does not fit this video")
	}
	return nil
}

// verifyResult is what one candidate looked like after being aligned to the video's audio.
type verifyResult struct {
	shift    float64 // median seconds the subtitle had to move
	scale    float64 // stretch factor ffsubsync needed (1.000 = none)
	score    float64 // ffsubsync's match score per subtitle line (higher = fits the audio better)
	hasScore bool    // false when ffsubsync's output had no readable score
	aligned  []byte  // the aligned .srt, ready to save
}

var reFFScore = regexp.MustCompile(`(?i)score[^0-9-]{0,8}(-?[0-9]+(?:\.[0-9]+)?)`)

// betterFit says whether candidate a fits the video better than candidate b.
func betterFit(a, b *verifyResult) bool {
	if a.hasScore && b.hasScore {
		return a.score > b.score
	}
	return math.Abs(a.shift) < math.Abs(b.shift)
}

// looksEnglish is a cheap guard against a foreign or garbled file: English dialogue
// is full of a few very common words.
func looksEnglish(cues []subCue) bool {
	common := map[string]bool{
		"the": true, "you": true, "and": true, "that": true, "this": true, "what": true,
		"have": true, "with": true, "for": true, "are": true, "not": true, "it": true,
		"is": true, "to": true, "of": true, "i": true,
	}
	total, hits := 0, 0
	for i, c := range cues {
		if i >= 400 {
			break
		}
		for _, w := range strings.Fields(strings.ToLower(c.T)) {
			w = strings.Trim(w, ".,!?;:\"'-()[]")
			total++
			if common[w] {
				hits++
			}
		}
	}
	return total > 0 && float64(hits)/float64(total) > 0.12
}

// verifyTiming aligns a temporary copy of the subtitle to the video's audio. It returns
// how far it had to move, how much it had to stretch, how well it matched, and the
// aligned file itself. It runs one at a time and at low priority so the server stays smooth.
func verifyTiming(videoPath string, data []byte) (*verifyResult, error) {
	bin := findBin("ffsubsync")
	if !strings.ContainsRune(bin, filepath.Separator) {
		return nil, fmt.Errorf("ffsubsync is not installed")
	}
	orig := parseSubtitle(decodeText(data))
	if len(orig) < 30 {
		return nil, fmt.Errorf("too few readable lines")
	}
	sort.SliceStable(orig, func(i, j int) bool { return orig[i].S < orig[j].S })

	syncSem <- struct{}{}
	defer func() { <-syncSem }()

	stamp := time.Now().UnixNano()
	in := filepath.Join(os.TempDir(), fmt.Sprintf("verify-%d-in.srt", stamp))
	out := filepath.Join(os.TempDir(), fmt.Sprintf("verify-%d-out.srt", stamp))
	defer os.Remove(in)
	defer os.Remove(out)

	var b strings.Builder
	for i, c := range orig {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, srtTime(c.S), srtTime(c.E), c.T)
	}
	if err := os.WriteFile(in, []byte(b.String()), 0o600); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	args := []string{videoPath, "-i", in, "-o", out, "--max-offset-seconds", "180", "--no-fix-framerate", "--max-subtitle-seconds", "8"}
	var cmd *exec.Cmd
	if n := findBin("nice"); strings.ContainsRune(n, filepath.Separator) {
		cmd = exec.CommandContext(ctx, n, append([]string{"-n", "10", bin}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	msg, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ffsubsync failed: %v %s", err, msg)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		return nil, err
	}
	aligned := parseSubtitle(decodeText(raw))
	if len(aligned)*100 < len(orig)*95 {
		return nil, fmt.Errorf("alignment kept too few lines")
	}
	sort.SliceStable(aligned, func(i, j int) bool { return aligned[i].S < aligned[j].S })

	n := len(orig)
	if len(aligned) < n {
		n = len(aligned)
	}
	shifts := make([]float64, n)
	for i := 0; i < n; i++ {
		shifts[i] = aligned[i].S - orig[i].S
	}
	sort.Float64s(shifts)
	median := shifts[n/2]

	span := orig[len(orig)-1].S - orig[0].S
	if span <= 0 {
		return nil, fmt.Errorf("subtitle timing is not usable")
	}
	scale := (aligned[len(aligned)-1].S - aligned[0].S) / span

	res := &verifyResult{shift: median, scale: scale, aligned: raw}
	if m := reFFScore.FindAllStringSubmatch(string(msg), -1); len(m) > 0 {
		if s, perr := strconv.ParseFloat(m[len(m)-1][1], 64); perr == nil {
			res.score = s / float64(len(orig))
			res.hasScore = true
		}
	}
	return res, nil
}

// tryBest chooses one subtitle for a video. An exact file-hash match is used directly.
// Otherwise candidates from OpenSubtitles and SubtitleCat are pooled, each is checked
// (English, length, audio alignment) and the one that fits the audio best is saved,
// already aligned. If none fits, nothing is saved, so the video has no automatic subtitle.
func (f *subFetcher) tryBestAligned(v *Video, keys []string, uploadDir string) error {
	final := filepath.Join(uploadDir, safeBase(v.Name)+".verified."+v.ID+".srt")
	isEpisode := v.Kind == "episode"

	// 1. Exact file-hash match from OpenSubtitles. It was made for this exact file.
	if hash, err := computeMovieHash(v.Path); err == nil {
		if results, err := f.searchByHashWithKeys(keys, hash, v.Season, v.Episode, isEpisode); err == nil {
			if best := pickBestHashMatch(results); best != nil {
				if data, err := f.downloadWithKeys(keys, best.fileID); err == nil {
					if err := f.saveChecked(v, data, final, true); err == nil {
						log.Printf("subtitle matched by file hash: %s", v.Name)
						return nil
					}
				}
			}
		}
	}

	// 2. Collect title candidates from both servers into one pool.
	var pool []verifyInput
	query := v.Group
	if !isEpisode {
		query = v.Title
	}
	if results, err := f.searchWithKeys(keys, query, v.Season, v.Episode, isEpisode); err != nil {
		log.Printf("opensubtitles search %s: %v", v.Name, err)
	} else {
		for _, r := range osTitleCandidates(results, v, verifyMaxOpenSubs) {
			data, err := f.downloadWithKeys(keys, r.fileID)
			if err != nil {
				log.Printf("opensubtitles download %s: %v", v.Name, err)
				if isQuotaOrAuthErr(err) {
					break
				}
				continue
			}
			pool = append(pool, verifyInput{
				label: fmt.Sprintf("opensubtitles %q (%d downloads)", r.movieTitle, r.downloads),
				data:  data,
				rank:  1,
			})
		}
	}
	for i, c := range scCandidatesFor(v) {
		if i >= verifyMaxSubCat {
			break
		}
		data, err := scFetchSRT(c.pageURL)
		if err != nil {
			log.Printf("subtitlecat %s: %v", c.title, err)
			continue
		}
		pool = append(pool, verifyInput{
			label: fmt.Sprintf("subtitlecat %q (%d downloads)", c.title, c.downloads),
			data:  data,
			rank:  2,
		})
	}
	if len(pool) == 0 {
		return fmt.Errorf("no confidently matching subtitle found: no candidates from either server")
	}
	log.Printf("subtitle pool for %s: %d candidates", v.Name, len(pool))

	// 3. Check each candidate against the video and keep the one that fits the audio best.
	var chosen *verifyResult
	chosenLabel := ""
	for _, p := range pool {
		cues := parseSubtitle(decodeText(p.data))
		if len(cues) < 30 {
			log.Printf("subtitle candidate %s rejected: too few readable lines", p.label)
			continue
		}
		if !looksEnglish(cues) {
			log.Printf("subtitle candidate %s rejected: does not look like English", p.label)
			continue
		}
		if err := lengthFits(v, cues); err != nil {
			log.Printf("subtitle candidate %s rejected: %v", p.label, err)
			continue
		}
		res, err := verifyTiming(v.Path, p.data)
		if err != nil {
			log.Printf("subtitle candidate %s rejected: %v", p.label, err)
			continue
		}
		if res.scale < verifyMinScale || res.scale > verifyMaxScale {
			log.Printf("subtitle candidate %s rejected: stretch %.3f is out of range", p.label, res.scale)
			continue
		}
		if math.Abs(res.shift) > verifyMaxMedianShift {
			log.Printf("subtitle candidate %s rejected: shift %+.1fs is too large", p.label, res.shift)
			continue
		}
		log.Printf("subtitle candidate %s: shift %+.1fs, stretch %.3f, score/line %.2f (hasScore=%v)",
			p.label, res.shift, res.scale, res.score, res.hasScore)
		if chosen == nil || betterFit(res, chosen) {
			chosen, chosenLabel = res, p.label
		}
		// Already in sync with the audio: no need to spend more CPU on other candidates.
		if math.Abs(res.shift) < 1.0 && math.Abs(res.scale-1) < 0.003 || (res.hasScore && res.score > 0.9) {
			break
		}
	}
	if chosen == nil {
		return fmt.Errorf("no confidently matching subtitle found: no candidate fit this video's timing")
	}
	if err := os.WriteFile(final, chosen.aligned, 0o640); err != nil {
		return err
	}
	log.Printf("subtitle chosen for %s: %s", v.Name, chosenLabel)
	return nil
}



// defaultSourcePref wins only when two candidates fit the movie equally well.
const defaultSourcePref = "subtitlecat"

type fetchedSub struct {
	source string
	label  string
	data   []byte
	exact  bool
	pen    float64 // how far the subtitle's length is from a normal fit; lower is better
}

// searchTitle is what to search for: the series name for episodes, and the plain
// movie title without the year for movies.
func searchTitle(v *Video) string {
	if v.Kind == "episode" {
		return v.Group
	}
	if t := strings.TrimSpace(v.mi.Title); t != "" {
		return t
	}
	return v.Title
}

// tryBest asks OpenSubtitles and SubtitleCat at the same time, keeps the candidates that are
// readable English and fit the movie's length, then saves the best one from each server.
// The best overall becomes ".a-default."; the other is kept as ".b-alt" for switching.
func (f *subFetcher) tryBest(v *Video, keys []string, uploadDir string) (retErr error) {
	setFetchStatus(v.ID, "searching", "Searching OpenSubtitles and SubtitleCat...")
	defer func() {
		switch {
		case retErr == nil:
			setFetchStatus(v.ID, "found", "Subtitle ready.")
		case strings.Contains(retErr.Error(), "unreachable"):
			setFetchStatus(v.ID, "error", "Subtitle servers are busy.")
		default:
			setFetchStatus(v.ID, "none", "No matching subtitle found on either server.")
		}
	}()
	isEpisode := v.Kind == "episode"
	query := searchTitle(v)

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		got    []fetchedSub
		failed bool
	)
	add := func(g fetchedSub) {
		mu.Lock()
		got = append(got, g)
		mu.Unlock()
	}

	if len(keys) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Exact file-hash match: made for this exact file, so nothing else is needed from this server.
			if hash, err := computeMovieHash(v.Path); err == nil {
				if results, err := f.searchByHashWithKeys(keys, hash, v.Season, v.Episode, isEpisode); err == nil {
					if best := pickBestHashMatch(results); best != nil {
						if data, err := f.downloadWithKeys(keys, best.fileID); err == nil {
							add(fetchedSub{source: "opensubtitles", label: "hash match", data: data, exact: true})
							return
						}
					}
				}
			}
			results, err := f.searchWithKeys(keys, query, v.Season, v.Episode, isEpisode)
			if err != nil {
				log.Printf("opensubtitles search %s: %v", v.Name, err)
				mu.Lock()
				failed = true
				mu.Unlock()
				return
			}
			for _, r := range osTitleCandidates(results, v, verifyMaxOpenSubs) {
				data, err := f.downloadWithKeys(keys, r.fileID)
				if err != nil {
					log.Printf("opensubtitles download %s: %v", v.Name, err)
					if isQuotaOrAuthErr(err) {
						break
					}
					continue
				}
				add(fetchedSub{
					source: "opensubtitles",
					label:  fmt.Sprintf("%q (%d downloads)", r.movieTitle, r.downloads),
					data:   data,
				})
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i, c := range scCandidatesFor(v) {
			if i >= verifyMaxSubCat {
				break
			}
			data, err := scFetchSRT(c.pageURL)
			if err != nil {
				log.Printf("subtitlecat %s: %v", c.title, err)
				continue
			}
			add(fetchedSub{
				source: "subtitlecat",
				label:  fmt.Sprintf("%q (%d downloads)", c.title, c.downloads),
				data:   data,
			})
		}
	}()
	wg.Wait()

	setFetchStatus(v.ID, "searching", fmt.Sprintf("Checking %d candidate subtitles...", len(got)))
	// Keep readable English whose last line fits the movie's length.
	dur := videoDuration(v.Path) // 0 when ffprobe is missing: then the length check is skipped
	var valid []fetchedSub
	for _, g := range got {
		cues := parseSubtitle(decodeText(g.data))
		if len(cues) < 30 || !looksEnglish(cues) {
			log.Printf("subtitle candidate %s %s rejected: not usable English", g.source, g.label)
			continue
		}
		last := 0.0
		for _, c := range cues {
			if c.E > last {
				last = c.E
			}
		}
		if dur > 0 {
			if last > dur*1.10 || last < dur*0.5 {
				log.Printf("subtitle candidate %s %s rejected: length does not fit", g.source, g.label)
				continue
			}
			g.pen = math.Abs(last/dur - 0.96) // dialogue normally ends a little before the credits finish
		}
		valid = append(valid, g)
	}
	if len(valid) == 0 {
		if failed {
			return fmt.Errorf("servers busy or unreachable, will retry")
		}
		return fmt.Errorf("no confidently matching subtitle found: no candidate passed checks")
	}

	// Best first: exact hash, then closest length fit, then the preferred server on a tie.
	sort.SliceStable(valid, func(i, j int) bool {
		a, b := valid[i], valid[j]
		if a.exact != b.exact {
			return a.exact
		}
		if math.Abs(a.pen-b.pen) > 0.01 {
			return a.pen < b.pen
		}
		return a.source == defaultSourcePref && b.source != defaultSourcePref
	})
	var perServer []fetchedSub
	seen := map[string]bool{}
	for _, g := range valid {
		if !seen[g.source] {
			seen[g.source] = true
			perServer = append(perServer, g)
		}
	}
	valid = perServer

	// Replace the previous downloaded set for this video, then save the new one.
	base := safeBase(v.Name)
	old, _ := filepath.Glob(filepath.Join(uploadDir, base+".*"+v.ID+".srt"))
	for _, p := range old {
		if strings.Contains(p, ".a-default.") || strings.Contains(p, ".b-alt") {
			_ = os.Remove(p)
		}
	}
	alt := 0
	for i, g := range valid {
		var name string
		if i == 0 {
			name = base + ".a-default." + g.source + "." + v.ID + ".srt"
		} else {
			name = fmt.Sprintf("%s.b-alt%d.%s.%s.srt", base, alt, g.source, v.ID)
			alt++
		}
		if err := os.WriteFile(filepath.Join(uploadDir, name), g.data, 0o640); err != nil {
			return err
		}
	}
	log.Printf("subtitle default for %s: %s %s (%d alternative(s) kept)",
		v.Name, valid[0].source, valid[0].label, len(valid)-1)
	return nil
}



// ---------- fetch status, shown in the player ----------

type fetchStatus struct {
	State string `json:"state"` // searching, found, none, error
	Msg   string `json:"msg"`
	At    int64  `json:"at"` // milliseconds
}

var (
	fetchStatusMu sync.Mutex
	fetchStatuses = map[string]fetchStatus{}
)

func setFetchStatus(id, state, msg string) {
	fetchStatusMu.Lock()
	fetchStatuses[id] = fetchStatus{State: state, Msg: msg, At: time.Now().UnixMilli()}
	fetchStatusMu.Unlock()
}

func getFetchStatus(id string) fetchStatus {
	fetchStatusMu.Lock()
	defer fetchStatusMu.Unlock()
	return fetchStatuses[id]
}

// handleSubStatus tells the player what the background fetch is doing for one video.
func (a *app) handleSubStatus(w http.ResponseWriter, r *http.Request) {
	snap, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	st := getFetchStatus(v.ID)
	// Wait until the library has been rebuilt, so the new subtitle is really visible.
	if st.State == "found" && snap.Scanned.UnixMilli() < st.At {
		st.State, st.Msg = "searching", "Applying the subtitle..."
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"state": st.State,
		"msg":   st.Msg,
		"at":    st.At,
		"tried": !a.subFetch.shouldTry(v.ID),
	})
}

// handleSubRefetch starts the automatic search again for one video.
func (a *app) handleSubRefetch(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	if getFetchStatus(v.ID).State == "searching" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	keys := a.store.Get().OpenSubtitlesKeys
	a.subFetch.markTried(v.ID)
	go func() {
		if err := a.subFetch.tryBest(v, keys, a.uploadDir); err == nil {
			a.rebuild()
			go a.presyncFetched()
		} else {
			log.Printf("subtitle search again %s: %v", v.Name, err)
		}
	}()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- search by hand ----------

type subHit struct {
	Ref    string `json:"ref"`
	Source string `json:"source"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// handleSubSearch searches both servers at the same time for a title typed by the person.
func (a *app) handleSubSearch(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = searchTitle(v)
	}
	isEpisode := v.Kind == "episode"
	keys := a.store.Get().OpenSubtitlesKeys
	qWords := words(q)

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		osHits []subHit
		scHits []subHit
		notes  []string
	)
	addNote := func(s string) {
		mu.Lock()
		notes = append(notes, s)
		mu.Unlock()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		if len(keys) == 0 {
			addNote("OpenSubtitles was skipped: add an API key in Settings.")
			return
		}
		res, err := a.subFetch.searchWithKeys(keys, q, v.Season, v.Episode, isEpisode)
		if err != nil {
			if isQuotaOrAuthErr(err) {
				addNote("OpenSubtitles: every key is out of quota or was rejected.")
			} else {
				addNote("OpenSubtitles: " + err.Error())
			}
			return
		}
		sort.SliceStable(res, func(i, j int) bool {
			mi, mj := titleMatches(qWords, res[i].movieTitle), titleMatches(qWords, res[j].movieTitle)
			if mi != mj {
				return mi
			}
			return res[i].downloads > res[j].downloads
		})
		var out []subHit
		for _, x := range res {
			if x.lang != "en" || x.bad {
				continue
			}
			if len(out) >= 25 {
				break
			}
			var parts []string
			if x.release != "" {
				parts = append(parts, x.release)
			}
			if x.year != 0 {
				parts = append(parts, strconv.Itoa(x.year))
			}
			if x.downloads > 0 {
				parts = append(parts, fmt.Sprintf("%d downloads", x.downloads))
			}
			out = append(out, subHit{
				Ref:    "os:" + strconv.Itoa(x.fileID),
				Source: "OpenSubtitles",
				Title:  x.movieTitle,
				Detail: strings.Join(parts, " · "),
			})
		}
		mu.Lock()
		osHits = out
		mu.Unlock()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		scQ := q
		if isEpisode && strings.EqualFold(q, searchTitle(v)) {
			scQ = fmt.Sprintf("%s S%02dE%02d", q, v.Season, v.Episode)
		}
		cands, err := scSearch(scQ)
		if err != nil {
			addNote("SubtitleCat: " + err.Error())
			return
		}
		sort.SliceStable(cands, func(i, j int) bool {
			mi, mj := titleMatches(qWords, cands[i].title), titleMatches(qWords, cands[j].title)
			if mi != mj {
				return mi
			}
			if cands[i].thumbsUp != cands[j].thumbsUp {
				return cands[i].thumbsUp
			}
			return cands[i].downloads > cands[j].downloads
		})
		var out []subHit
		for _, c := range cands {
			if len(out) >= 25 {
				break
			}
			detail := fmt.Sprintf("%d downloads", c.downloads)
			if c.thumbsUp {
				detail += " · rated good"
			}
			out = append(out, subHit{Ref: "sc:" + c.pageURL, Source: "SubtitleCat", Title: c.title, Detail: detail})
		}
		mu.Lock()
		scHits = out
		mu.Unlock()
	}()
	wg.Wait()

	// Alternate the two servers so the best of each is at the top.
	hits := []subHit{}
	for i := 0; i < len(osHits) || i < len(scHits); i++ {
		if i < len(osHits) {
			hits = append(hits, osHits[i])
		}
		if i < len(scHits) {
			hits = append(hits, scHits[i])
		}
	}
	if notes == nil {
		notes = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "notes": notes, "query": q})
}

// handleSubGet downloads one subtitle chosen from the search results and makes it the
// subtitle for this video. It starts with no delay, since the old delay was for another file.
func (a *app) handleSubGet(w http.ResponseWriter, r *http.Request) {
	_, v, ok := a.videoFor(w, r)
	if !ok {
		return
	}
	var in struct {
		Ref string `json:"ref"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	var (
		data []byte
		err  error
		tag  string
	)
	switch {
	case strings.HasPrefix(in.Ref, "os:"):
		keys := a.store.Get().OpenSubtitlesKeys
		if len(keys) == 0 {
			writeError(w, http.StatusBadRequest, "Add an OpenSubtitles key in Settings first.")
			return
		}
		fileID, convErr := strconv.Atoi(strings.TrimPrefix(in.Ref, "os:"))
		if convErr != nil {
			writeError(w, http.StatusBadRequest, "That subtitle reference is not valid.")
			return
		}
		tag = "opensubtitles"
		data, err = a.subFetch.downloadWithKeys(keys, fileID)
	case strings.HasPrefix(in.Ref, "sc:"):
		rel := strings.TrimPrefix(in.Ref, "sc:")
		if !strings.HasPrefix(rel, "subs/") || !strings.HasSuffix(rel, ".html") || strings.Contains(rel, "..") {
			writeError(w, http.StatusBadRequest, "That subtitle reference is not valid.")
			return
		}
		tag = "subtitlecat"
		data, err = scFetchSRT(rel)
	default:
		writeError(w, http.StatusBadRequest, "That subtitle reference is not valid.")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "The subtitle could not be downloaded: "+err.Error())
		return
	}
	if len(parseSubtitle(decodeText(data))) < 10 {
		writeError(w, http.StatusBadRequest, "That subtitle file has no readable lines.")
		return
	}
	path := filepath.Join(a.uploadDir, safeBase(v.Name)+".uploaded."+tag+"."+v.ID+".srt")
	if err := os.WriteFile(path, data, 0o640); err != nil {
		writeError(w, http.StatusInternalServerError, "The subtitle could not be saved.")
		return
	}
	a.rebuild()
	id := makeID(path)
	if err := a.state.update(v.ID, func(vs *VideoState) {
		vs.Sub = id
		vs.SubPrefs = &SubPrefs{Offset: 0, Scale: 1, On: true}
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "The choice could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}