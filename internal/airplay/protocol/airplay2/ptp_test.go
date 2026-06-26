package airplay2

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestPTPSocketOptionsOnUDPConn(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			t.Skipf("sandbox does not permit UDP sockets: %v", err)
		}
		t.Fatal(err)
	}
	defer conn.Close()
	if err := setUDPTTL(conn, 255); err != nil {
		t.Fatalf("setUDPTTL() error = %v", err)
	}
	if err := setUDPNoChecksum(conn); err != nil {
		t.Fatalf("setUDPNoChecksum() error = %v", err)
	}
}
