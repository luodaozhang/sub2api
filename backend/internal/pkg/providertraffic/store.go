// Package providertraffic collects metadata only. No synchronous I/O in gateway callbacks.
package providertraffic

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type event struct {
	Seq                     uint64
	At                      int64
	Kind, Request, Attempt  string
	User, Up, Down, Decoded int64
	Meta                    *metadata
}
type metadata struct {
	Session      string `json:",omitempty"`
	Model        string `json:",omitempty"`
	Route        string `json:",omitempty"`
	Client       string `json:",omitempty"`
	Account      int64  `json:",omitempty"`
	Prev         string `json:",omitempty"`
	Cause        int    `json:",omitempty"`
	Retry        string `json:",omitempty"`
	Code         int    `json:",omitempty"`
	Number       int64  `json:",omitempty"`
	Protocol     string `json:",omitempty"`
	UpEncoding   string `json:",omitempty"`
	DownEncoding string `json:",omitempty"`
	Partial      bool   `json:",omitempty"`
	Unknown      bool   `json:",omitempty"`
	Dropped      uint64 `json:",omitempty"`
	LostSeconds  uint64 `json:",omitempty"`
	Active       int64  `json:",omitempty"`
	Unscoped     uint64 `json:",omitempty"`
}
type recorder struct {
	id                           string
	key                          []byte
	gzip                         bool
	now                          func() time.Time
	q, priority                  chan event
	stop, done                   chan struct{}
	active                       sync.Map
	count                        atomic.Int64
	seq, dropped, lost, unscoped atomic.Uint64
	db                           *sql.DB
}

var current atomic.Pointer[recorder]

func Start(dsn string) func() {
	if os.Getenv("COMPANY_TRAFFIC_ENABLED") != "1" {
		return func() {}
	}
	key := os.Getenv("COMPANY_TRAFFIC_HMAC")
	if len(key) < 32 {
		slog.Warn("provider traffic disabled: missing HMAC key")
		return func() {}
	}
	db, err := sql.Open("postgres", dsn+" connect_timeout=2 application_name=company_traffic")
	if err != nil {
		slog.Warn("provider traffic disabled: database initialization")
		return func() {}
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	r := &recorder{id: uuid.NewString(), key: []byte(key), gzip: os.Getenv("COMPANY_TRAFFIC_GZIP") == "1", now: time.Now, q: make(chan event, 8192), priority: make(chan event, 2048), db: db, stop: make(chan struct{}), done: make(chan struct{})}
	current.Store(r)
	go r.run()
	slog.Info("provider traffic started", "version", 1, "explicit_gzip", r.gzip)
	return func() {
		current.CompareAndSwap(r, nil)
		close(r.stop)
		select {
		case <-r.done:
		case <-time.After(4 * time.Second):
			slog.Warn("provider traffic shutdown timeout")
		}
	}
}
func (r *recorder) emit(e event) {
	e.Seq = r.seq.Add(1)
	ch := r.priority
	if e.Kind == "second" || e.Kind == "ws_second" {
		ch = r.q
	}
	select {
	case ch <- e:
	default:
		r.dropped.Add(1)
		if ch == r.q {
			r.lost.Add(1)
		}
	}
}
func (r *recorder) health(kind string) event {
	return event{Seq: r.seq.Add(1), Kind: kind, At: r.now().UnixMilli(), Meta: &metadata{Active: r.count.Load(), Dropped: r.dropped.Load(), LostSeconds: r.lost.Load(), Unscoped: r.unscoped.Load()}}
}

const insertSQL = `
INSERT INTO company_traffic.events(instance,seq,at_utc,kind,request_id,attempt_id,user_id,up_bytes,down_bytes,decoded_bytes,meta)
SELECT $1::uuid,"Seq",to_timestamp("At"/1000.0),"Kind",nullif("Request",'')::uuid,nullif("Attempt",'')::uuid,"User","Up","Down","Decoded","Meta"
FROM jsonb_to_recordset($2::jsonb) AS t("Seq" bigint,"At" bigint,"Kind" text,"Request" text,"Attempt" text,"User" bigint,"Up" bigint,"Down" bigint,"Decoded" bigint,"Meta" jsonb)
ON CONFLICT(instance,seq) DO NOTHING`

func (r *recorder) write(batch []event) bool {
	data, err := json.Marshal(batch)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = r.db.ExecContext(ctx, insertSQL, r.id, string(data))
	return err == nil
}
func (r *recorder) flushSeconds(all bool) {
	before := r.now().Unix()
	r.active.Range(func(k, _ any) bool {
		m := k.(*meter)
		m.mu.Lock()
		if all || m.second < before {
			m.flushLocked()
		}
		m.mu.Unlock()
		return true
	})
}

// Bound each maintenance job to a small indexed chunk, outside gateway connections.
func (r *recorder) expire() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := r.db.ExecContext(ctx, `DELETE FROM company_traffic.events WHERE ctid IN (
 (SELECT ctid FROM company_traffic.events WHERE kind='second' AND at_utc < now()-interval '7 days' ORDER BY at_utc LIMIT 4000)
 UNION ALL
 (SELECT ctid FROM company_traffic.events WHERE kind='ws_second' AND at_utc < now()-interval '7 days' ORDER BY at_utc LIMIT 1000)
 UNION ALL
 (SELECT ctid FROM company_traffic.events WHERE at_utc < now()-interval '30 days' ORDER BY at_utc LIMIT 1500))`)
	if err != nil {
		slog.Warn("provider traffic retention deferred")
	}
}

func (r *recorder) run() {
	defer close(r.done)
	defer r.db.Close()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	batch := make([]event, 0, 512)
	batch = append(batch, r.health("start"))
	failed := false
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if !r.write(batch) && !r.write(batch) {
			r.dropped.Add(uint64(len(batch)))
			for _, e := range batch {
				if e.Kind == "second" || e.Kind == "ws_second" {
					r.lost.Add(1)
				}
			}
			if !failed {
				slog.Warn("provider traffic batch failed; gateway unaffected")
			}
			failed = true
		} else if failed {
			slog.Info("provider traffic writer recovered")
			failed = false
		}
		clear(batch)
		batch = batch[:0]
	}
	add := func(e event) {
		batch = append(batch, e)
		if len(batch) == cap(batch) {
			flush()
		}
	}
	flush()
	last := r.now()
	lastCleanup := last
	var drops uint64
	for {
		select {
		case <-r.stop:
			r.flushSeconds(true)
			for {
				select {
				case e := <-r.priority:
					add(e)
				case e := <-r.q:
					add(e)
				default:
					add(r.health("stop"))
					flush()
					return
				}
			}
		case <-tick.C:
			r.flushSeconds(false)
			if r.now().Sub(last) >= 5*time.Second {
				last = r.now()
				add(r.health("heartbeat"))
				flush()
				if !failed && last.Sub(lastCleanup) >= 3*time.Minute {
					lastCleanup = last
					r.expire()
				}
				if n := r.dropped.Load(); n != drops {
					slog.Warn("provider traffic incomplete", "dropped", n)
					drops = n
				}
			}
		case e := <-r.priority:
			add(e)
		case e := <-r.q:
			add(e)
		}
	}
}
