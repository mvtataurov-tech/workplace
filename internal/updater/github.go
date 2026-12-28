package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultAPIBaseURL — базовый URL GitHub API.
	DefaultAPIBaseURL = "https://api.github.com"
	// latestReleasePath — последний опубликованный релиз проекта.
	latestReleasePath = "/repos/mvtataurov-tech/workplace/releases/latest"
	// apiTimeout — таймаут запроса метаданных релиза.
	apiTimeout = 15 * time.Second
)

// Asset — файл релиза (бинарник или подпись).
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// ReleaseInfo — метаданные релиза GitHub.
type ReleaseInfo struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// Version — версия релиза без префикса v.
func (r *ReleaseInfo) Version() string {
	return strings.TrimPrefix(r.TagName, "v")
}

// CheckForUpdate возвращает последний релиз, если он новее currentVersion,
// иначе nil (обновлений нет). Ошибка — сбой GitHub API или разбора ответа.
func (u *Updater) CheckForUpdate(currentVersion string) (*ReleaseInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	rel, err := u.latestRelease(ctx)
	if err != nil {
		return nil, err
	}
	if compareVersions(rel.Version(), currentVersion) <= 0 {
		return nil, nil
	}
	return rel, nil
}

// latestRelease запрашивает метаданные последнего релиза.
func (u *Updater) latestRelease(ctx context.Context) (*ReleaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.apiBaseURL+latestReleasePath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "workplace-updater/"+u.CurrentVersion())
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("запрос к GitHub API: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errors.New("GitHub API: релизы не найдены (404)")
	default:
		return nil, fmt.Errorf("GitHub API вернул %s", resp.Status)
	}
	var rel ReleaseInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("разбор ответа GitHub API: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("GitHub API: релиз без tag_name")
	}
	return &rel, nil
}
