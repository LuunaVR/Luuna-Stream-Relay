// Package netsim is a local "bad network" for tests: a TCP forwarder whose
// behaviour can be changed while connections are open.
//
// It reproduces what an application sees on a poor internet link, not packet
// loss itself (TCP hides that): added delay and jitter, a speed cap, a freeze
// that holds every byte for a while and then releases the backlog at once, and
// abrupt connection cuts. The bytes in flight are bounded, so a frozen or slow
// link applies backpressure to the sender like a real one.
//
// Everything stays on loopback; nothing outside the process is touched.
package netsim

import (
	"math/rand"
	"net"
	"sync"
	"time"
)

const (
	chunkSize = 16 << 10
	// inflightChunks bounds the data held inside the link (256 KiB).
	inflightChunks = 16
	pollInterval   = 5 * time.Millisecond
)

// Link forwards connections accepted on its address to a target address.
type Link struct {
	ln     net.Listener
	target string

	mu       sync.Mutex
	delay    time.Duration
	jitter   time.Duration
	rate     float64 // bytes per second; 0 = unlimited
	frozen   bool
	conns    map[net.Conn]struct{}
	rng      *rand.Rand
	closed   bool
	wg       sync.WaitGroup
	forwardN int64 // bytes delivered, both directions
}

// Listen starts a link on an ephemeral loopback port forwarding to target.
func Listen(target string) (*Link, error) { return ListenOn("127.0.0.1:0", target) }

// ListenOn is Listen on a chosen address (use a loopback address).
func ListenOn(addr, target string) (*Link, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	l := &Link{ln: ln, target: target, conns: map[net.Conn]struct{}{}, rng: rand.New(rand.NewSource(1))}
	l.wg.Add(1)
	go l.accept()
	return l, nil
}

// Addr is the address clients connect to.
func (l *Link) Addr() string { return l.ln.Addr().String() }

// Set changes delay, jitter (extra random delay up to jitter) and the speed
// cap in bytes per second (0 = unlimited). It applies to data not yet delivered.
func (l *Link) Set(delay, jitter time.Duration, bytesPerSec float64) {
	l.mu.Lock()
	l.delay, l.jitter, l.rate = delay, jitter, bytesPerSec
	l.mu.Unlock()
}

// Freeze holds all data (both directions) while on; releasing delivers the
// backlog as fast as the link allows.
func (l *Link) Freeze(on bool) {
	l.mu.Lock()
	l.frozen = on
	l.mu.Unlock()
}

// Cut closes every open connection immediately. New connections are accepted.
func (l *Link) Cut() {
	l.mu.Lock()
	for c := range l.conns {
		c.Close()
	}
	l.mu.Unlock()
}

// Delivered returns the number of bytes forwarded so far.
func (l *Link) Delivered() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.forwardN
}

// Close stops the link and closes its connections.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.ln.Close()
	l.Cut()
	l.wg.Wait()
}

func (l *Link) accept() {
	defer l.wg.Done()
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		up, err := net.Dial("tcp", l.target)
		if err != nil {
			c.Close()
			continue
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			c.Close()
			up.Close()
			return
		}
		// Small socket buffers keep the bytes in flight bounded, so a frozen or
		// slow link pushes back on the sender like a real one.
		for _, conn := range []net.Conn{c, up} {
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.SetReadBuffer(32 << 10)
				_ = tc.SetWriteBuffer(32 << 10)
			}
		}
		l.conns[c] = struct{}{}
		l.conns[up] = struct{}{}
		l.mu.Unlock()
		l.wg.Add(2)
		go l.pump(c, up)
		go l.pump(up, c)
	}
}

type chunk struct {
	data []byte
	at   time.Time
}

// pump forwards src to dst through a bounded queue so that delay, rate and
// freeze apply to delivery while the reader keeps the sender flowing until the
// queue is full.
func (l *Link) pump(src, dst net.Conn) {
	defer l.wg.Done()
	q := make(chan chunk, inflightChunks)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(q)
		for {
			buf := make([]byte, chunkSize)
			n, err := src.Read(buf)
			if n > 0 {
				q <- chunk{data: buf[:n], at: time.Now()}
			}
			if err != nil {
				return
			}
		}
	}()
	var lastDeliver, nextAllowed time.Time
	for ch := range q {
		l.mu.Lock()
		delay, jitter := l.delay, l.jitter
		extra := time.Duration(0)
		if jitter > 0 {
			extra = time.Duration(l.rng.Int63n(int64(jitter)))
		}
		l.mu.Unlock()
		due := ch.at.Add(delay + extra)
		if due.Before(lastDeliver) {
			due = lastDeliver // never reorder
		}
		for {
			l.mu.Lock()
			frozen, rate, closed := l.frozen, l.rate, l.closed
			l.mu.Unlock()
			if closed {
				break
			}
			now := time.Now()
			if frozen || now.Before(due) || (rate > 0 && now.Before(nextAllowed)) {
				time.Sleep(pollInterval)
				continue
			}
			if rate > 0 {
				nextAllowed = now.Add(time.Duration(float64(len(ch.data)) / rate * float64(time.Second)))
			}
			break
		}
		lastDeliver = due
		if _, err := dst.Write(ch.data); err != nil {
			src.Close()
			break
		}
		l.mu.Lock()
		l.forwardN += int64(len(ch.data))
		l.mu.Unlock()
	}
	// Close both ends like a real hang-up, then drain the queue so the reader
	// (possibly blocked pushing into it) can exit.
	dst.Close()
	src.Close()
	for range q {
	}
	wg.Wait()
}
