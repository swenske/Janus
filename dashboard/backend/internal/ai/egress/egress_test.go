package egress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckURL(t *testing.T) {
	for base, ok := range map[string]bool{
		"https://api.anthropic.com":   true,
		"http://127.0.0.1:11434":      false, // AllowHTTP off
		"https://user:pw@api.example": false,
		"https://api.example/?key=x":  false,
		"ftp://api.example":           false,
	} {
		if err := CheckURL(base, Options{}); (err == nil) != ok {
			t.Errorf("%s: %v", base, err)
		}
	}
	for base, ok := range map[string]bool{
		"http://127.0.0.1:11434":   true,
		"http://192.168.1.20:1234": true,
		"http://[fd00::5]:8000":    true,
		"http://8.8.8.8":           false,
		"http://ollama.lan:11434":  false, // a name may resolve anywhere
	} {
		if err := CheckURL(base, Options{AllowHTTP: true}); (err == nil) != ok {
			t.Errorf("AllowHTTP %s: %v", base, err)
		}
	}
}

func TestIdleAndCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		switch r.URL.Path {
		case "/slow":
			_, _ = io.WriteString(w, "a")
			fl.Flush()
			time.Sleep(300 * time.Millisecond)
			_, _ = io.WriteString(w, "b")
		case "/drip": // a byte every 50 ms: never idle for 200 ms
			for range 10 {
				_, _ = io.WriteString(w, "x")
				fl.Flush()
				time.Sleep(50 * time.Millisecond)
			}
		case "/big":
			_, _ = io.WriteString(w, strings.Repeat("y", 2000))
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, Options{AllowHTTP: true, Idle: 200 * time.Millisecond, MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) (string, error) {
		resp, err := c.Get(srv.URL + path)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}
	if _, err := read("/slow"); err == nil {
		t.Error("an idle answer wasn't cut")
	}
	if b, err := read("/drip"); err != nil || len(b) != 10 {
		t.Errorf("a slow but steady answer: %q %v", b, err)
	}
	if _, err := read("/big"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("cap: %v", err)
	}
}
