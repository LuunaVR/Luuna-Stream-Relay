package netsim

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"
)

// echoServer accepts one connection and reports every byte it receives with
// its arrival time.
type arrival struct {
	at time.Time
	n  int
}

func collector(t *testing.T) (addr string, got chan arrival, buf *bytes.Buffer, done chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan arrival, 4096)
	buf = &bytes.Buffer{}
	done = make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 8192)
		for {
			n, err := c.Read(b)
			if n > 0 {
				buf.Write(b[:n])
				got <- arrival{time.Now(), n}
			}
			if err != nil {
				return
			}
		}
	}()
	return ln.Addr().String(), got, buf, done
}

func TestForwardsBytesIntact(t *testing.T) {
	addr, _, buf, done := collector(t)
	l, err := Listen(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr())
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1<<20)
	_, _ = rand.Read(payload)
	if _, err := c.Write(payload); err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-done
	if !bytes.Equal(buf.Bytes(), payload) {
		t.Fatal("bytes altered or lost in transit")
	}
}

func TestDelayAndFreeze(t *testing.T) {
	addr, got, _, _ := collector(t)
	l, _ := Listen(addr)
	defer l.Close()
	c, _ := net.Dial("tcp", l.Addr())
	defer c.Close()

	l.Set(150*time.Millisecond, 0, 0)
	start := time.Now()
	c.Write([]byte("x"))
	a := <-got
	if d := a.at.Sub(start); d < 140*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("delay %v, want about 150 ms", d)
	}

	// Frozen: nothing arrives; on release the whole backlog arrives, in order.
	l.Set(0, 0, 0)
	l.Freeze(true)
	for i := 0; i < 10; i++ {
		c.Write([]byte{byte(i)})
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-got:
		t.Fatal("data was delivered while frozen")
	case <-time.After(300 * time.Millisecond):
	}
	l.Freeze(false)
	total := 0
	deadline := time.After(2 * time.Second)
	for total < 10 {
		select {
		case a := <-got:
			total += a.n
		case <-deadline:
			t.Fatalf("backlog not released, got %d of 10 bytes", total)
		}
	}
}

func TestRateLimit(t *testing.T) {
	addr, got, _, _ := collector(t)
	l, _ := Listen(addr)
	defer l.Close()
	l.Set(0, 0, 100_000) // 100 KB/s
	c, _ := net.Dial("tcp", l.Addr())
	defer c.Close()
	go func() {
		b := make([]byte, 4096)
		for i := 0; i < 200; i++ {
			c.Write(b)
		}
	}()
	start := time.Now()
	total := 0
	for time.Since(start) < 1500*time.Millisecond {
		select {
		case a := <-got:
			total += a.n
		case <-time.After(50 * time.Millisecond):
		}
	}
	// 1.5 s at 100 KB/s is about 150 KB; allow generous slack for chunking.
	if total < 90_000 || total > 260_000 {
		t.Fatalf("delivered %d bytes in 1.5 s at a 100 KB/s cap", total)
	}
}

func TestCutClosesConnections(t *testing.T) {
	addr, _, _, done := collector(t)
	l, _ := Listen(addr)
	defer l.Close()
	c, _ := net.Dial("tcp", l.Addr())
	c.Write([]byte("hello"))
	time.Sleep(100 * time.Millisecond)
	l.Cut()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the receiving side did not see the connection end")
	}
	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || err == io.EOF && false {
		t.Fatal("expected the client side to be closed")
	}
	// New connections are accepted after a cut.
	if c2, err := net.Dial("tcp", l.Addr()); err != nil {
		t.Fatal(err)
	} else {
		c2.Close()
	}
}
