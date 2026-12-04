package localcmd

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
)

func TestTCPRelay(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		got, _ := io.ReadAll(c) // until the relay half-closes
		_, _ = c.Write(append([]byte("echo:"), got...))
		_ = c.Close()
	}()
	var out bytes.Buffer
	if err := tcpRelay(context.Background(), ln.Addr().String(), strings.NewReader("hi"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "echo:hi" {
		t.Fatalf("%q", out.String())
	}
	for _, bad := range []string{"10.0.0.1:5900", "example.com:80", "nohost"} {
		if err := tcpRelay(context.Background(), bad, strings.NewReader(""), io.Discard); err == nil {
			t.Errorf("%s: relayed", bad)
		}
	}
	// A closed loopback port fails to dial.
	if err := tcpRelay(context.Background(), "localhost:1", strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("closed port")
	}
	// The command runs the relay.
	cmd := newTCPRelayCmd(nil)
	cmd.SetArgs([]string{"10.1.1.1:1"})
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatal(err)
	}
}
