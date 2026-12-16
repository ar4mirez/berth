package api

import (
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/ar4mirez/berth/internal/ops"
)

// asksEvery is how often the asks are read while someone follows them.
const asksEvery = 5 * time.Second

// AskEvent is an `ask` event of GET /v1/asks/follow: an ask that opened, or changed who asks.
type AskEvent struct {
	Org string  `json:"org"`
	Ask ops.Ask `json:"ask"`
}

// ResolvedEvent is a `resolved` event: an ask that isn't open any more (answered, or allowed
// another way).
type ResolvedEvent struct {
	Org string `json:"org"`
	ID  string `json:"id"`
}

// followAsks is `GET /v1/asks/follow`: every open ask as an event, and then each that opens or
// closes, until the client goes away. The orgs are read while a client follows, and not otherwise.
func (o Options) followAsks(w http.ResponseWriter, req *http.Request) {
	if _, err := o.caller(req); err != nil {
		fail(w, err)
		return
	}
	s := newStream(w)
	if f, ok := w.(http.Flusher); ok {
		f.Flush() // there may be nothing to say for a long while
	}
	every := o.AsksEvery
	if every <= 0 {
		every = asksEvery
	}
	open := map[string]map[string]string{} // org -> id -> its sources, as sent
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		a := o.NewApp(io.Discard, io.Discard)
		orgs := a.OrgDirs()
		for org, ids := range open {
			if !slices.Contains(orgs, org) { // destroyed: nothing of it is open
				for id := range ids {
					s.send("resolved", ResolvedEvent{Org: org, ID: id})
				}
				delete(open, org)
			}
		}
		for _, org := range orgs {
			if ops.NeedOrg(a, org) != nil {
				continue
			}
			asks, err := ops.GetAsks(req.Context(), a, org, true)
			if err != nil || req.Context().Err() != nil {
				continue
			}
			// Read all of them, and send the first few: the rest wait for room.
			all := map[string]bool{}
			for _, q := range asks.Asks {
				all[q.ID] = true
			}
			asks.Asks = asks.Asks[:min(len(asks.Asks), ops.AsksShown)]
			now := map[string]string{}
			for _, q := range asks.Asks {
				seen := ""
				for _, src := range q.Sources {
					seen += src + " "
				}
				now[q.ID] = seen
				if open[org][q.ID] != seen {
					s.send("ask", AskEvent{Org: org, Ask: q})
				}
			}
			for id, seen := range open[org] {
				if _, ok := now[id]; ok {
					continue
				}
				if all[id] {
					now[id] = seen
					continue
				}
				s.send("resolved", ResolvedEvent{Org: org, ID: id})
			}
			open[org] = now
		}
		select {
		case <-req.Context().Done():
			return
		case <-tick.C:
		}
	}
}
