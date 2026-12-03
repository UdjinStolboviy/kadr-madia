package importer

import "testing"

func TestCanonicalPlatformURLSharesOneIdentityPerMedia(t *testing.T) {
	same := [][]string{
		{"https://www.youtube.com/watch?v=jNQXAC9IVRw", "https://youtu.be/jNQXAC9IVRw?si=abc", "https://m.youtube.com/watch?v=jNQXAC9IVRw&t=5s&utm_source=x", "https://www.youtube.com/shorts/jNQXAC9IVRw", "https://www.youtube.com/embed/jNQXAC9IVRw"},
		{"https://www.tiktok.com/@a/video/7234567890123456789", "https://tiktok.com/@b/video/7234567890123456789?is_copy_url=1"},
		{"https://vimeo.com/123456789", "https://player.vimeo.com/video/123456789?h=abc"},
	}
	for _, g := range same {
		want := CanonicalPlatformURL(g[0])
		for _, u := range g[1:] {
			if got := CanonicalPlatformURL(u); got != want {
				t.Errorf("%s = %q, want %q", u, got, want)
			}
		}
	}
	if CanonicalPlatformURL("https://www.youtube.com/watch?v=AAAAAAAAAAA") == CanonicalPlatformURL("https://www.youtube.com/watch?v=BBBBBBBBBBB") {
		t.Error("different videos share a key")
	}
	if got := CanonicalPlatformURL("https://www.reddit.com/r/x/comments/abc/?utm_source=share#c"); got != "https://reddit.com/r/x/comments/abc" {
		t.Errorf("generic: %q", got)
	}
}
