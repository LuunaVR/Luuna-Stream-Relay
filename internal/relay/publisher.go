package relay

import (
	"context"
	"net"
	"sync/atomic"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
)

// outMsg is one message queued for the outgoing session.
type outMsg struct {
	typ  uint8
	ts   uint32
	body []byte
}

// publisher owns one outgoing RTMP session. It runs independently from the
// ingest connection; the channel loop feeds it through a bounded queue.
type publisher struct {
	target  publish.Target
	dialer  func(ctx context.Context, network, addr string) (net.Conn, error)
	timeout time.Duration

	queue       chan outMsg
	stop        chan struct{}
	events      chan<- pubEvent
	id          uint64
	queuedLen   atomic.Int64
	queuedBytes atomic.Int64
	sentBytes   atomic.Uint64
}

type pubEventKind int

const (
	pubConnected pubEventKind = iota
	pubFailed
	pubClosed
)

type pubEvent struct {
	id   uint64
	kind pubEventKind
	err  error
}

func newPublisher(id uint64, t publish.Target, dialer func(ctx context.Context, network, addr string) (net.Conn, error),
	queueLen int, timeout time.Duration, events chan<- pubEvent) *publisher {
	return &publisher{
		target:  t,
		dialer:  dialer,
		timeout: timeout,
		queue:   make(chan outMsg, queueLen),
		stop:    make(chan struct{}),
		events:  events,
		id:      id,
	}
}

// enqueue is non-blocking; it reports false if the queue is full.
func (p *publisher) enqueue(m outMsg) bool {
	select {
	case p.queue <- m:
		p.queuedLen.Add(1)
		p.queuedBytes.Add(int64(len(m.body)))
		return true
	default:
		return false
	}
}

func (p *publisher) emit(kind pubEventKind, err error) {
	// The channel loop always drains events; never block forever on exit.
	select {
	case p.events <- pubEvent{id: p.id, kind: kind, err: err}:
	case <-time.After(5 * time.Second):
	}
}

func (p *publisher) run() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-p.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer cancel()

	conn, err := rtmp.DialPublish(ctx, rtmp.PublishOptions{
		ServerURL:    p.target.ServerURL,
		StreamKey:    p.target.Key,
		FourCCList:   []string{"hvc1", "avc1", "av01", "mp4a"},
		Timeout:      p.timeout,
		WriteTimeout: 10 * time.Second,
		Dialer:       p.dialer,
	})
	if err != nil {
		p.emit(pubFailed, err)
		return
	}
	p.emit(pubConnected, nil)
	for {
		select {
		case <-p.stop:
			conn.Close()
			p.emit(pubClosed, nil)
			return
		case <-conn.Done():
			p.emit(pubFailed, conn.Err())
			return
		case m := <-p.queue:
			p.queuedLen.Add(-1)
			p.queuedBytes.Add(-int64(len(m.body)))
			if err := conn.WriteMedia(m.typ, m.ts, m.body); err != nil {
				p.emit(pubFailed, err)
				return
			}
			p.sentBytes.Add(uint64(len(m.body)))
		}
	}
}

// flush discards everything waiting in the queue and returns how many
// messages were dropped. Used when the destination has fallen too far behind.
func (p *publisher) flush() int {
	n := 0
	for {
		select {
		case m := <-p.queue:
			p.queuedLen.Add(-1)
			p.queuedBytes.Add(-int64(len(m.body)))
			n++
		default:
			return n
		}
	}
}
