package mail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
)

func TestRejectsBeforeDial(t *testing.T) {
	a := Account{Address: "a@ex.com", Password: "secret\npassword", IMAPHost: "127.0.0.1", SMTPHost: "127.0.0.1"}
	if err := Check(context.Background(), a); err == nil || !strings.Contains(err.Error(), "newline") {
		t.Fatal(err)
	}
	a.Password = "app-password"
	if err := Send(context.Background(), a, "not-an-email", "Hi", "body"); err == nil {
		t.Fatal("recipient")
	}
	if _, err := Search(context.Background(), a, "", 1); err == nil {
		t.Fatal("empty search")
	}
	if _, err := Discover(context.Background(), nil, "bad domain"); err == nil {
		t.Fatal("domain")
	}
}

func TestIMAPSearch(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		ioWrite(conn, "* OK ready\r\n")
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			tag := fields[0]
			switch strings.ToUpper(fields[1]) {
			case "LOGIN":
				ioWrite(conn, tag+" OK\r\n")
			case "SELECT":
				ioWrite(conn, tag+" OK\r\n")
			case "SEARCH":
				ioWrite(conn, "* SEARCH 4\r\n"+tag+" OK\r\n")
			case "FETCH":
				ioWrite(conn, "* 4 FETCH (BODY[HEADER.FIELDS (FROM SUBJECT DATE)] {40}\r\n")
				ioWrite(conn, "From: Ada\r\nSubject: Lease\r\n\r\n)\r\n")
				ioWrite(conn, tag+" OK\r\n")
			default:
				ioWrite(conn, tag+" OK\r\n")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	a := Account{Address: "a@ex.com", Password: "app-password-value", IMAPHost: host, IMAPPort: atoi(port), IMAPTLS: false, SMTPHost: host, SMTPPort: 2525}
	msgs, err := Search(context.Background(), a, "lease", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].From, "Ada") || msgs[0].Subject != "Lease" {
		t.Fatalf("%+v", msgs)
	}
}

func ioWrite(conn net.Conn, s string) { _, _ = conn.Write([]byte(s)) }

func atoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}
