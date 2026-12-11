package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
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
				ioWrite(conn, "* 4 FETCH (BODY[HEADER.FIELDS (FROM SUBJECT DATE)])\r\n")
				ioWrite(conn, "From: Ada\r\nSubject: Lease\r\n")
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

func TestReadKeepsBodyAndMarksSeen(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sawStore := make(chan string, 1)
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
			case "LOGIN", "SELECT":
				ioWrite(conn, tag+" OK\r\n")
			case "SEARCH":
				ioWrite(conn, "* SEARCH 4\r\n"+tag+" OK\r\n")
			case "FETCH":
				if strings.Contains(line, "HEADER") {
					lit := "From: Ada\r\nSubject: Lease\r\n"
					ioWrite(conn, fmt.Sprintf("* 4 FETCH (BODY[HEADER] {%d}\r\n%s)\r\n%s OK\r\n", len(lit), lit, tag))
				} else {
					lit := "and the shop opens at six"
					ioWrite(conn, fmt.Sprintf("* 4 FETCH (BODY[TEXT] {%d}\r\n%s)\r\n%s OK\r\n", len(lit), lit, tag))
				}
			case "STORE":
				sawStore <- line
				ioWrite(conn, tag+" OK\r\n")
			default:
				ioWrite(conn, tag+" OK\r\n")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	a := Account{Address: "a@ex.com", Password: "app-password-value", IMAPHost: host, IMAPPort: atoi(port), IMAPTLS: false, SMTPHost: host}
	msgs, err := Read(context.Background(), a, "lease", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Subject != "Lease" || !strings.Contains(msgs[0].Body, "and the shop opens") {
		t.Fatalf("%+v", msgs)
	}
	select {
	case line := <-sawStore:
		if !strings.Contains(line, "\\Seen") {
			t.Fatal(line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read did not mark the message seen")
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
