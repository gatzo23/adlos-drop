package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	GitHubRepo     = "gatzo23/adlos-drop"
	ReleasesAPIURL = "https://api.github.com/repos/" + GitHubRepo + "/releases/latest"
	ReleasesWebURL = "https://github.com/" + GitHubRepo + "/releases/latest"
)

// CurrentVersion is injected at release build time via -ldflags.
var CurrentVersion = "dev"

// Result represents the outcome of a GitHub Releases version check.
type Result struct {
	Current         string
	Latest          string
	URL             string
	UpdateAvailable bool
	UpToDate        bool
	Err             error
}

type githubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
}

// CheckLatest queries the public GitHub Releases API for a newer version of adlos-drop.
func CheckLatest(ctx context.Context) Result {
	res := Result{
		Current: CurrentVersion,
		URL:     ReleasesWebURL,
	}
	checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, ReleasesAPIURL, nil)
	if err != nil {
		res.Err = err
		return res
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "adlos-drop/"+CurrentVersion)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		res.Err = err
		return res
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return res
	}
	if resp.StatusCode != http.StatusOK {
		res.Err = fmt.Errorf("HTTP %d", resp.StatusCode)
		return res
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		res.Err = err
		return res
	}
	res.Latest = strings.TrimSpace(rel.TagName)
	if rel.HTMLURL != "" {
		res.URL = strings.TrimSpace(rel.HTMLURL)
	}
	if res.Latest == "" {
		return res
	}

	if CurrentVersion == "" || CurrentVersion == "dev" {
		return res
	}
	if compareSemver(res.Latest, CurrentVersion) > 0 {
		res.UpdateAvailable = true
	} else {
		res.UpToDate = true
	}
	return res
}

// FormatStatusLine returns a compact German status line for /status.
func FormatStatusLine(ctx context.Context) string {
	r := CheckLatest(ctx)
	if r.UpdateAvailable {
		return fmt.Sprintf("• ⬆️ Update verfügbar: `%s` (installiert: `%s`) – %s", r.Latest, r.Current, r.URL)
	}
	if r.UpToDate {
		return fmt.Sprintf("• ✅ Version: `%s` (aktuell)", r.Current)
	}
	return fmt.Sprintf("• ℹ️ Version: `%s`", r.Current)
}

func parseSemver(tag string) []int {
	s := strings.TrimSpace(tag)
	s = strings.TrimLeft(s, "vV")
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			n = 0
		}
		out = append(out, n)
	}
	return out
}

func compareSemver(a, b string) int {
	pa := parseSemver(a)
	pb := parseSemver(b)
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va > vb {
			return 1
		}
		if va < vb {
			return -1
		}
	}
	return 0
}
