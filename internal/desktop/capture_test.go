package desktop

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestPageBoundaries(t *testing.T) {
	for _, tc := range []struct {
		url               string
		frontend, capture bool
	}{
		{"mygo://localhost/", true, false},
		{"mygo://localhost/settings", true, false},
		{"mygo://other/", false, false},
		{"http://mygo.localhost/", false, false},
		{"http://other.mygo.localhost/", false, false},
		{"https://mygo.localhost./", false, false},
		{"http://localhost:8080/path", false, true},
		{"http://[::1]:8080/path", false, true},
		{"https://example.com/", false, true},
		{"https://name:secret@example.com/", false, false},
		{"file:///C:/Windows/", false, false},
		{"about:blank", false, false},
		{"//example.com/", false, false},
	} {
		if got := isFrontendURL(tc.url); got != tc.frontend {
			t.Errorf("isFrontendURL(%q) = %v, want %v", tc.url, got, tc.frontend)
		}
		if got := isCaptureURL(tc.url); got != tc.capture {
			t.Errorf("isCaptureURL(%q) = %v, want %v", tc.url, got, tc.capture)
		}
	}
}

func TestCapturePNGLimits(t *testing.T) {
	for _, tc := range []struct {
		width, height int
		ok            bool
	}{
		{maxPNGWidth, maxPNGHeight, true},
		{maxPNGWidth + 1, 1, false},
		{1, maxPNGHeight + 1, false},
	} {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, tc.width, tc.height))); err != nil {
			t.Fatal(err)
		}
		if err := validatePNG(b.Bytes()); (err == nil) != tc.ok {
			t.Errorf("validatePNG(%dx%d) = %v, want valid: %v", tc.width, tc.height, err, tc.ok)
		}
	}
	if err := validatePNG([]byte("not a PNG")); err == nil {
		t.Fatal("accepted invalid PNG")
	}
	if err := validatePNG(make([]byte, maxPNGBytes+1)); err == nil {
		t.Fatal("accepted oversized PNG")
	}
}
