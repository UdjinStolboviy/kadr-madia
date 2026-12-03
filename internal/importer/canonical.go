package importer

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

var (
	reYouTubeID = regexp.MustCompile(`^[A-Za-z0-9_-]{6,20}$`)
	reDigits    = regexp.MustCompile(`^\d{5,25}$`)
)

// CanonicalPlatformURL reduces a page URL of an allowlisted site to a stable
// identity so that the same media reached through different links (youtu.be,
// watch?v=, shorts, tracking parameters, www/m hosts) shares one cache entry.
// It never touches the network. When the id cannot be read from the URL the
// result is the URL without fragment, tracking parameters and www/m prefixes.
func CanonicalPlatformURL(raw string) string {
	u, err := ValidateURL(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	site := siteOfHost(u.Hostname())
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	path := strings.Trim(u.Path, "/")
	segs := strings.Split(path, "/")
	q := u.Query()
	switch site {
	case "youtube":
		var id string
		switch {
		case host == "youtu.be":
			id = segs[0]
		case len(segs) >= 2 && (segs[0] == "shorts" || segs[0] == "embed" || segs[0] == "live" || segs[0] == "v"):
			id = segs[1]
		case segs[0] == "watch":
			id = q.Get("v")
		}
		if reYouTubeID.MatchString(id) {
			return "youtube:" + id
		}
	case "tiktok":
		for i, s := range segs {
			if s == "video" && i+1 < len(segs) && reDigits.MatchString(segs[i+1]) {
				return "tiktok:" + segs[i+1]
			}
		}
	case "vimeo":
		for _, s := range segs {
			if reDigits.MatchString(s) {
				return "vimeo:" + s
			}
		}
	}
	// Generic: drop tracking and fragments, keep the parameters that identify content.
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || lk == "si" || lk == "feature" || lk == "fbclid" || lk == "igshid" || lk == "t" || lk == "ref" {
			q.Del(k)
		}
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	h := strings.TrimPrefix(strings.TrimPrefix(host, "www."), "m.")
	out := "https://" + h + "/" + path
	if len(parts) > 0 {
		out += "?" + strings.Join(parts, "&")
	}
	return out
}
