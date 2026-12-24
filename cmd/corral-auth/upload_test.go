package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// slowBody sends its text only after a pause.
type slowBody struct {
	pause time.Duration
	text  *strings.Reader
}

func (s *slowBody) Read(p []byte) (int, error) {
	time.Sleep(s.pause)
	s.pause = 0
	return s.text.Read(p)
}

// ReadTimeout includes the body. A signed-in caller's upload may take longer
// than that; a stranger may not hold a connection open for longer.
func TestServer_ReadTimeoutSparesAnAuthenticatedUpload(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	}))
	defer upstream.Close()
	g, err := newGateway(context.Background(), "", "", "", "", upstream.URL, []byte(testCookieKey))
	if err != nil {
		t.Fatal(err)
	}
	g.peerToken = "peer-service-token"
	srv := newServer("", g.handler())
	if srv.ReadTimeout == 0 || srv.ReadHeaderTimeout == 0 {
		t.Fatal("the server does not limit how long an anonymous request may take")
	}
	srv.ReadTimeout = 200 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	base := "http://" + ln.Addr().String()

	req, err := http.NewRequest(http.MethodPost, base+"/api/datavolumes/upload", &slowBody{600 * time.Millisecond, strings.NewReader("image")})
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer peer-service-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK || string(body) != "image" {
		t.Errorf("slow upload: HTTP %d, %q, %v, want it whole", resp.StatusCode, body, err)
	}

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(conn); err != nil {
		t.Errorf("an anonymous request with no body held its connection open: %v", err)
	}
}
