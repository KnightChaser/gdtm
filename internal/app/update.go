package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/browser"
)

const (
	githubLatestReleaseURL = "https://api.github.com/repos/KnightChaser/gdtm/releases/latest"
	githubRepoURL          = "https://github.com/KnightChaser/gdtm"
)

// UpdateCheckResult describes the result of checking GitHub for a newer release.
type UpdateCheckResult struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	HasUpdate      bool   `json:"hasUpdate"`
	ReleaseURL     string `json:"releaseUrl"`
	CheckedAt      string `json:"checkedAt"`
}

// CheckForUpdates queries the latest GitHub release and compares it to the running version.
func (a *App) CheckForUpdates() (UpdateCheckResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return checkForUpdates(ctx, http.DefaultClient, githubLatestReleaseURL, a.AppInfo().Version)
}

// OpenExternalURL opens a trusted repository/release URL in the system browser.
func (a *App) OpenExternalURL(rawURL string) error {
	if rawURL != githubRepoURL && !strings.HasPrefix(rawURL, githubRepoURL+"/") {
		return errors.New("unsupported external URL")
	}
	return browser.OpenURL(rawURL)
}

func checkForUpdates(ctx context.Context, client *http.Client, endpoint, currentVersion string) (UpdateCheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return UpdateCheckResult{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gdtm/"+strings.TrimPrefix(currentVersion, "v"))

	resp, err := client.Do(req)
	if err != nil {
		return UpdateCheckResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return UpdateCheckResult{}, fmt.Errorf("update check failed with HTTP %d", resp.StatusCode)
	}

	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return UpdateCheckResult{}, err
	}
	latest := strings.TrimSpace(payload.TagName)
	if latest == "" {
		return UpdateCheckResult{}, errors.New("latest release tag is empty")
	}
	releaseURL := strings.TrimSpace(payload.HTMLURL)
	if !strings.HasPrefix(releaseURL, githubRepoURL+"/") {
		releaseURL = githubRepoURL + "/releases/latest"
	}

	return UpdateCheckResult{
		CurrentVersion: strings.TrimPrefix(currentVersion, "v"),
		LatestVersion:  strings.TrimPrefix(latest, "v"),
		HasUpdate:      isNewerVersion(currentVersion, latest),
		ReleaseURL:     releaseURL,
		CheckedAt:      time.Now().Local().Format("2006-01-02 15:04:05"),
	}, nil
}

func isNewerVersion(current, latest string) bool {
	curNums, curPre, ok1 := parseSemver(current)
	latNums, latPre, ok2 := parseSemver(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if latNums[i] != curNums[i] {
			return latNums[i] > curNums[i]
		}
	}
	// Stable release (no prerelease suffix) is newer than a prerelease of the same tuple.
	return curPre != "" && latPre == ""
}

func parseSemver(raw string) (nums [3]int, pre string, ok bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return nums, "", false
	}
	for i := 0; i < 3; i++ {
		v, err := strconv.Atoi(parts[i])
		if err != nil || v < 0 {
			return nums, "", false
		}
		nums[i] = v
	}
	return nums, pre, true
}
