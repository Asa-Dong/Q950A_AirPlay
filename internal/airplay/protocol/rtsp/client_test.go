package rtsp

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
)

func TestDoWritesRequestAndReadsResponse(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	done := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(serverConn)
		var b strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				done <- "read error: " + err.Error()
				return
			}
			b.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		_, _ = io.WriteString(serverConn, "RTSP/1.0 200 OK\r\nCSeq: 1\r\nPublic: OPTIONS, ANNOUNCE\r\nContent-Length: 2\r\n\r\nOK")
		done <- b.String()
	}()

	client := NewClient(clientConn)
	resp, err := client.Do(Request{
		Method: "OPTIONS",
		URI:    "*",
		Headers: map[string]string{
			"User-Agent": "q950a-airplay-output-test",
		},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if string(resp.Body) != "OK" {
		t.Fatalf("Body = %q, want OK", resp.Body)
	}

	req := <-done
	for _, want := range []string{
		"OPTIONS * RTSP/1.0\r\n",
		"CSeq: 1\r\n",
		"User-Agent: q950a-airplay-output-test\r\n",
	} {
		if !strings.Contains(req, want) {
			t.Fatalf("request missing %q in:\n%s", want, req)
		}
	}
}
