package raop

import (
	"bufio"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"testing"

	bplist "q950a-airplay-output/internal/airplay/protocol/plist"
	"q950a-airplay-output/internal/airplay/protocol/rtsp"
)

func TestSetPeersRequest(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()

	requests := make(chan []byte, 1)
	go func() {
		defer serverConn.Close()
		reader := textproto.NewReader(bufio.NewReader(serverConn))
		line, err := reader.ReadLine()
		if err != nil {
			t.Error(err)
			return
		}
		headers, err := reader.ReadMIMEHeader()
		if err != nil {
			t.Error(err)
			return
		}
		body := make([]byte, 0)
		if n := headers.Get("Content-Length"); n != "" {
			length, err := strconv.Atoi(n)
			if err != nil {
				t.Error(err)
				return
			}
			body = make([]byte, length)
			if _, err := io.ReadFull(reader.R, body); err != nil {
				t.Error(err)
				return
			}
		}
		if !strings.HasPrefix(line, "SETPEERS /peer-list-changed RTSP/1.0") {
			t.Errorf("request line = %q", line)
		}
		if got := headers.Get("Content-Type"); got != "application/x-apple-binary-plist" {
			t.Errorf("content-type = %q", got)
		}
		serverConn.Write([]byte("RTSP/1.0 200 OK\r\nCSeq: 1\r\nContent-Length: 0\r\n\r\n"))
		requests <- body
	}()

	session := &Session{
		device: Device{Host: "127.0.0.1", Port: 7000},
		config: Config{
			ClientInstance: "client",
			ActiveRemote:   "remote",
			UserAgent:      "test",
		},
		client: rtsp.NewClient(clientConn),
		uri:    "rtsp://127.0.0.1/session",
	}
	defer session.Close()
	resp, err := session.SetPeers([]string{"192.0.2.10", "192.0.2.20"}, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body := <-requests
	parsed, err := bplist.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	items, ok := parsed.([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("parsed SETPEERS body = %#v", parsed)
	}
	if items[0] != "192.0.2.10" || items[1] != "192.0.2.20" {
		t.Fatalf("SETPEERS peers = %#v", items)
	}
}
