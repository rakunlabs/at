package devfs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestOAuthLoopback: the helper reports its port, accepts nothing until it
// knows the state, ignores redirects with another state, returns the code
// of the right one, and ends when its input closes.
func TestOAuthLoopback(t *testing.T) {
	var opened []string
	previous := OpenURL
	OpenURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { OpenURL = previous })

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- Run(t.TempDir(), []string{"oauth-loopback", ""}, inR, outW, io.Discard)
		_ = outW.Close()
	}()
	out := bufio.NewScanner(outR)
	next := func() map[string]any {
		t.Helper()
		if !out.Scan() {
			t.Fatal("helper ended early")
		}
		var v map[string]any
		_ = json.Unmarshal(out.Bytes(), &v)
		return v
	}
	fmt.Fprintln(inW, `{"timeout_seconds":30}`)
	port := int(next()["port"].(float64))
	base := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	get := func(q string) int {
		resp, err := http.Get(base + q)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("?code=x&state=whatever"); code != http.StatusNotFound {
		t.Fatalf("redirect accepted before the state was known: %d", code)
	}
	fmt.Fprintln(inW, `{"state":"short","open":"https://as.example/authorize"}`)
	if v := next(); v["opened"] != false {
		t.Fatalf("short state accepted: %v", v)
	}
	fmt.Fprintln(inW, `{"state":"abcdefghijklmnopqrst","open":"file:///etc/passwd"}`)
	if v := next(); v["opened"] != false || len(opened) != 0 {
		t.Fatalf("non-http URL opened: %v %v", v, opened)
	}
	fmt.Fprintln(inW, `{"state":"abcdefghijklmnopqrst","open":"https://as.example/authorize?x=1"}`)
	if v := next(); v["opened"] != true || len(opened) != 1 {
		t.Fatalf("open: %v %v", v, opened)
	}
	if code := get("?code=x&state=other-state-entirely"); code != http.StatusNotFound {
		t.Fatalf("foreign state accepted: %d", code)
	}
	if code := get("?code=the-code&state=abcdefghijklmnopqrst"); code != http.StatusOK {
		t.Fatalf("redirect: %d", code)
	}
	if v := next(); v["code"] != "the-code" || v["state"] != "abcdefghijklmnopqrst" {
		t.Fatalf("result: %v", v)
	}
	if c := <-done; c != 0 {
		t.Fatalf("exit %d", c)
	}

	// Closing the input cancels a waiting sign-in.
	inR2, inW2 := io.Pipe()
	var buf strings.Builder
	done2 := make(chan int, 1)
	go func() { done2 <- Run(t.TempDir(), []string{"oauth-loopback", ""}, inR2, &buf, io.Discard) }()
	fmt.Fprintln(inW2, `{}`)
	time.Sleep(100 * time.Millisecond)
	_ = inW2.Close()
	select {
	case c := <-done2:
		if c != 3 || !strings.Contains(buf.String(), "cancelled") {
			t.Fatalf("cancel: %d %s", c, buf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not end when its input closed")
	}
}
