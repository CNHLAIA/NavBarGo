package nav

import (
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const maxBody = 24 << 20

var (
	errConflict  = errors.New("收藏已在其他页面更新，请刷新后重试")
	errDuplicate = errors.New("同一位置已收藏这个网址")
	errFolder    = errors.New("文件夹不存在或层级无效")
	errURL       = errors.New("请输入有效的 HTTP 或 HTTPS 网址")
	recordID     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

type Folder struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Parent string `json:"parent"`
	Emoji  string `json:"emoji"`
}

type Bookmark struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Folder string `json:"folder"`
	Note   string `json:"note"`
	Icon   string `json:"icon"`
}

// Slice order is the persisted order within each location.
type Library struct {
	Folders   []Folder   `json:"folders"`
	Bookmarks []Bookmark `json:"bookmarks"`
	Pins      []string   `json:"pins"`
}

type Snapshot struct {
	Revision int64   `json:"revision"`
	Library  Library `json:"library"`
}

func normalizeURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) > 8192 || strings.ContainsFunc(value, unicode.IsControl) {
		return "", errURL
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.Opaque != "" {
		return "", errURL
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errURL
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", errURL
		}
		port = strconv.FormatUint(number, 10)
	}
	switch {
	case port != "" && !(port == "80" && parsed.Scheme == "http") && !(port == "443" && parsed.Scheme == "https"):
		parsed.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		parsed.Host = "[" + host + "]"
	default:
		parsed.Host = host
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String(), nil
}

func capturedIconURL(value string) string {
	normalized, err := normalizeURL(value)
	if err != nil {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.User != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func validIcon(value string) bool {
	if value == "" {
		return true
	}
	if strings.HasPrefix(value, "data:") {
		format, encoded, ok := strings.Cut(value, ",")
		if !ok || len(value) > 2<<20 {
			return false
		}
		switch strings.ToLower(format) {
		case "data:image/png;base64", "data:image/jpeg;base64", "data:image/gif;base64", "data:image/webp;base64", "data:image/x-icon;base64", "data:image/vnd.microsoft.icon;base64":
			_, err := base64.StdEncoding.DecodeString(encoded)
			return len(encoded) > 0 && err == nil
		default:
			return false
		}
	}
	_, err := normalizeURL(value)
	return err == nil
}

func (folder *Folder) validate() error {
	folder.Name = strings.TrimSpace(folder.Name)
	if !recordID.MatchString(folder.ID) || slices.Contains([]string{"home", "all", "inbox"}, folder.ID) || folder.Name == "" || len(folder.Name) > 1024 || len(folder.Emoji) > 128 {
		return errFolder
	}
	return nil
}
func (item *Bookmark) validate() error {
	if !recordID.MatchString(item.ID) {
		return errors.New("书签标识无效")
	}
	address, err := normalizeURL(item.URL)
	if err != nil {
		return err
	}
	item.URL = address
	item.Title = strings.TrimSpace(item.Title)
	if item.Title == "" {
		parsed, _ := url.Parse(address)
		item.Title = strings.TrimPrefix(parsed.Hostname(), "www.")
	}
	if len(item.Title) > 4096 || len(item.Note) > 64<<10 {
		return errors.New("书签标题或备注过长")
	}
	if !validIcon(item.Icon) {
		return errors.New("图标格式或大小无效")
	}
	return nil
}

func (library *Library) validate() error {
	if len(library.Folders) > 5000 || len(library.Bookmarks) > 30000 {
		return errors.New("收藏数量超出实例限制")
	}
	if library.Folders == nil {
		library.Folders = []Folder{}
	}
	if library.Bookmarks == nil {
		library.Bookmarks = []Bookmark{}
	}
	if library.Pins == nil {
		library.Pins = []string{}
	}
	parents := make(map[string]string, len(library.Folders))
	for i := range library.Folders {
		folder := &library.Folders[i]
		if err := folder.validate(); err != nil {
			return err
		}
		if _, exists := parents[folder.ID]; exists {
			return errFolder
		}
		parents[folder.ID] = folder.Parent
	}
	for id := range parents {
		for parent, depth := id, 0; parent != ""; depth++ {
			next, exists := parents[parent]
			if !exists || depth >= 96 {
				return errFolder
			}
			parent = next
		}
	}

	ids := make(map[string]bool, len(library.Bookmarks))
	type location struct{ folder, address string }
	locations := make(map[location]bool, len(library.Bookmarks))
	for i := range library.Bookmarks {
		item := &library.Bookmarks[i]
		if ids[item.ID] {
			return errors.New("书签标识无效")
		}
		ids[item.ID] = true
		if _, exists := parents[item.Folder]; item.Folder != "" && !exists {
			return errFolder
		}
		if err := item.validate(); err != nil {
			return err
		}
		key := location{item.Folder, item.URL}
		if locations[key] {
			return errDuplicate
		}
		locations[key] = true

	}
	seen := make(map[string]bool, len(library.Pins))
	for _, id := range library.Pins {
		if !ids[id] || seen[id] {
			return errors.New("置顶引用无效")
		}
		seen[id] = true
	}
	return nil
}
