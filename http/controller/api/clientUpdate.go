package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
)

type ClientRelease struct {
	Version  string `json:"version"`
	Build    int    `json:"build"`
	Notes    string `json:"notes"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

var releaseVersion = regexp.MustCompile(`^\d{1,6}\.\d{1,6}\.\d{1,6}$`)
var releaseFilename = regexp.MustCompile(`^rustdesk-[A-Za-z0-9._-]{1,140}$`)
var releaseDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func validClientRelease(target string, r ClientRelease) bool {
	validTarget := target == "windows-x86_64" || target == "windows-aarch64" || target == "macos-x86_64" || target == "macos-aarch64"
	extension := strings.HasSuffix(r.Filename, ".dmg")
	if strings.HasPrefix(target, "windows-") {
		extension = strings.HasSuffix(r.Filename, "-install.exe")
	}
	return validTarget && extension && releaseVersion.MatchString(r.Version) && r.Build >= 0 &&
		releaseFilename.MatchString(r.Filename) && releaseDigest.MatchString(r.SHA256) &&
		r.Size > 0 && r.Size <= 1024*1024*1024 && len(r.Notes) <= 8000
}

// A release is published by an operator, not by an unauthenticated HTTP write.
// Absence of a manifest deliberately disables enterprise update notifications.
func loadClientReleases(root string) (map[string]ClientRelease, error) {
	file, err := os.Open(filepath.Join(root, "stable.json"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32769))
	if err != nil {
		return nil, err
	}
	if len(data) > 32768 {
		return nil, os.ErrInvalid
	}
	var releases map[string]ClientRelease
	if err = json.Unmarshal(data, &releases); err != nil {
		return nil, err
	}
	for target, release := range releases {
		if !validClientRelease(target, release) {
			return nil, os.ErrInvalid
		}
	}
	return releases, nil
}

func clientUpdateHandler(root string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		target := c.Query("platform") + "-" + c.Query("arch")
		releases, err := loadClientReleases(root)
		if os.IsNotExist(err) {
			c.Status(http.StatusNoContent)
			return
		}
		if err != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		release, ok := releases[target]
		if !ok {
			c.Status(http.StatusNoContent)
			return
		}
		c.JSON(http.StatusOK, release)
	}
}

func clientDownloadHandler(root string) gin.HandlerFunc {
	return func(c *gin.Context) {
		releases, err := loadClientReleases(root)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		var release *ClientRelease
		for _, candidate := range releases {
			if candidate.Filename == c.Param("filename") {
				copy := candidate
				release = &copy
				break
			}
		}
		if release == nil {
			c.Status(http.StatusNotFound)
			return
		}
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		resolvedFile, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, release.Filename))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		relative, err := filepath.Rel(resolvedRoot, resolvedFile)
		if err != nil || relative != release.Filename {
			c.Status(http.StatusNotFound)
			return
		}
		file, err := os.Open(resolvedFile)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != release.Size {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		digest := sha256.New()
		if _, err = io.Copy(digest, file); err != nil || hex.EncodeToString(digest.Sum(nil)) != release.SHA256 {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		if _, err = file.Seek(0, io.SeekStart); err != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Header("Content-Type", "application/octet-stream")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": release.Filename}))
		http.ServeContent(c.Writer, c.Request, release.Filename, info.ModTime(), file)
	}
}

func ClientUpdateRoutes(group *gin.RouterGroup) {
	root := filepath.Join(global.Config.Gin.ResourcesPath, "client-releases")
	group.GET("/client-update", clientUpdateHandler(root))
	group.GET("/client-update/download/:filename", clientDownloadHandler(root))
}
