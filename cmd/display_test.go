package cmd

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestListenLoopback_RefusesTheNetwork(t *testing.T) {
	if l, err := listenLoopback("0.0.0.0:0"); err == nil {
		_ = l.Close()
		t.Fatal("a port without a sign-in must not be open to the network")
	}
}

func TestForward(t *testing.T) {
	l, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- forward(ctx, l, func() (net.Conn, error) {
			ours, theirs := net.Pipe()
			go func() { _, _ = io.Copy(theirs, theirs) }()
			return ours, nil
		})
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forward does not end")
	}
	// The open connection ends too.
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(got); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("err = %v", err)
	}
}
