package rtsp

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Client struct {
	conn      net.Conn
	r         *textproto.Reader
	cseq      int
	timeout   time.Duration
	cipher    ControlCipher
	mu        sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

type ControlCipher interface {
	Encrypt([]byte) ([]byte, error)
	DecryptBlock(ciphertextWithTag []byte, blockLen uint16) ([]byte, error)
}

type Request struct {
	Method  string
	URI     string
	Headers map[string]string
	Body    []byte
}

type Response struct {
	Proto      string
	StatusCode int
	Status     string
	Headers    textproto.MIMEHeader
	Body       []byte
}

func Dial(addr string, timeout time.Duration) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	client := NewClient(conn)
	client.timeout = timeout
	return client, nil
}

func NewClient(conn net.Conn) *Client {
	return &Client{
		conn: conn,
		r:    textproto.NewReader(bufio.NewReader(conn)),
	}
}

func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.conn.Close()
	})
	return c.closeErr
}

func (c *Client) SetControlCipher(cipher ControlCipher) {
	c.cipher = cipher
}

func (c *Client) Do(req Request) (*Response, error) {
	// RTSP is a request/response stream. Serialize requests so CSeq and the
	// buffered response reader cannot be interleaved by volume updates and
	// teardown running concurrently.
	c.mu.Lock()
	defer c.mu.Unlock()

	if req.Method == "" {
		return nil, errors.New("rtsp: method is required")
	}
	uri := req.URI
	if uri == "" {
		uri = "*"
	}

	c.cseq++
	headers := make(map[string]string, len(req.Headers)+2)
	for k, v := range req.Headers {
		headers[k] = v
	}
	headers["CSeq"] = strconv.Itoa(c.cseq)
	if len(req.Body) > 0 {
		headers["Content-Length"] = strconv.Itoa(len(req.Body))
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s %s RTSP/1.0\r\n", req.Method, uri)
	writeHeaders(&buf, headers)
	buf.WriteString("\r\n")
	buf.Write(req.Body)

	if c.timeout > 0 {
		_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
		defer c.conn.SetDeadline(time.Time{})
	}
	wire := buf.Bytes()
	if c.cipher != nil {
		traceRTSP("tx plaintext method=%s uri=%s bytes=%d", req.Method, uri, len(wire))
		encrypted, err := c.cipher.Encrypt(wire)
		if err != nil {
			return nil, err
		}
		wire = encrypted
		traceRTSP("tx encrypted method=%s uri=%s bytes=%d", req.Method, uri, len(wire))
	}
	if _, err := c.conn.Write(wire); err != nil {
		return nil, err
	}
	if c.cipher != nil {
		return c.readEncryptedResponse()
	}
	return c.readResponse()
}

func writeHeaders(w io.Writer, headers map[string]string) {
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s: %s\r\n", k, headers[k])
	}
}

func (c *Client) readEncryptedResponse() (*Response, error) {
	var plain []byte
	for {
		var lenBuf [2]byte
		if _, err := io.ReadFull(c.r.R, lenBuf[:]); err != nil {
			return nil, err
		}
		blockLen := uint16(lenBuf[0]) | uint16(lenBuf[1])<<8
		block := make([]byte, int(blockLen)+16)
		if _, err := io.ReadFull(c.r.R, block); err != nil {
			return nil, err
		}
		part, err := c.cipher.DecryptBlock(block, blockLen)
		if err != nil {
			return nil, err
		}
		traceRTSP("rx encrypted block=%d wire=%d plaintext=%d", blockLen, len(block)+2, len(part))
		plain = append(plain, part...)
		headerEnd := bytes.Index(plain, []byte("\r\n\r\n"))
		if headerEnd < 0 {
			continue
		}
		headerText := string(plain[:headerEnd])
		contentLength := 0
		for _, line := range strings.Split(headerText, "\r\n") {
			key, value, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(strings.TrimSpace(key), "Content-Length") {
				if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
					contentLength = n
				}
			}
		}
		total := headerEnd + 4 + contentLength
		if len(plain) >= total {
			traceRTSP("rx plaintext bytes=%d", total)
			return parseResponseBytes(plain[:total])
		}
	}
}

func traceRTSP(format string, args ...any) {
	if os.Getenv("RTSP_TRACE") == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "RTSP_TRACE: "+format+"\n", args...)
}

func parseResponseBytes(data []byte) (*Response, error) {
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(data)))
	line, err := reader.ReadLine()
	if err != nil {
		return nil, err
	}
	proto, statusCode, status, err := parseStatusLine(line)
	if err != nil {
		return nil, err
	}
	headers, err := reader.ReadMIMEHeader()
	if err != nil {
		return nil, err
	}
	var body []byte
	if n, err := strconv.Atoi(headers.Get("Content-Length")); err == nil && n > 0 {
		body = make([]byte, n)
		if _, err := io.ReadFull(reader.R, body); err != nil {
			return nil, err
		}
	}
	return &Response{
		Proto:      proto,
		StatusCode: statusCode,
		Status:     status,
		Headers:    headers,
		Body:       body,
	}, nil
}

func (c *Client) readResponse() (*Response, error) {
	line, err := c.r.ReadLine()
	if err != nil {
		return nil, err
	}
	proto, statusCode, status, err := parseStatusLine(line)
	if err != nil {
		return nil, err
	}
	headers, err := c.r.ReadMIMEHeader()
	if err != nil {
		return nil, err
	}

	var body []byte
	if n, err := strconv.Atoi(headers.Get("Content-Length")); err == nil && n > 0 {
		body = make([]byte, n)
		if _, err := io.ReadFull(c.r.R, body); err != nil {
			return nil, err
		}
	}

	return &Response{
		Proto:      proto,
		StatusCode: statusCode,
		Status:     status,
		Headers:    headers,
		Body:       body,
	}, nil
}

func parseStatusLine(line string) (string, int, string, error) {
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 {
		return "", 0, "", fmt.Errorf("rtsp: malformed status line %q", line)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return "", 0, "", fmt.Errorf("rtsp: malformed status code %q", parts[1])
	}
	status := ""
	if len(parts) == 3 {
		status = parts[2]
	}
	return parts[0], code, status, nil
}
