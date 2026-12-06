package gui

import (
	"time"

	"github.com/Allergic2Bulletz/wani/internal/appdata"
	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/pond"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// autoStartHosting opens and starts serving this device's own pond, if one
// exists — matching the plan's "hosting auto-starts on launch" decision.
// It's fine if none exists yet; the Host tab's "create a pond" flow is how
// one gets created.
func (s *Server) autoStartHosting() {
	p, err := pond.Open(s.opts.DataDir)
	if err != nil {
		return
	}
	s.startHosting(p)
}

// startHosting takes ownership of an already created or opened pond and
// begins serving it in the background until Stop is called.
func (s *Server) startHosting(p *pond.Pond) {
	s.hostMu.Lock()
	s.hostPond = p
	s.host = pond.NewHost(p, s.opts.ServerURL, pond.HostEvents{
		OnOnlineChange: func(online bool) {
			s.hostMu.Lock()
			s.hostUp = online
			s.hostMu.Unlock()
		},
	})
	host := s.host
	s.hostMu.Unlock()

	go host.Run(s.bgCtx) //nolint:errcheck // runs until bgCtx is canceled on Stop

	// Subscribe to the host's own mail-room events in-process, the same
	// way watchPond does for a joined pond over the network — otherwise
	// the host never gets a live toast for its own incoming mail, only
	// finding out on the next poll of its Ponds-tab row (still correct,
	// just slower by up to ~5s).
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(s.opts.DataDir))
	if err != nil {
		return
	}
	ownerID := owner.Fingerprint()
	ch, unsubscribe := host.Subscribe(ownerID)
	go func() {
		defer unsubscribe()
		for {
			select {
			case <-s.bgCtx.Done():
				return
			case ev := <-ch:
				if ev.Type != protocol.PondEventInbox || ev.File == nil {
					continue
				}
				s.broker.publish(map[string]any{
					"type":    "pond_inbox",
					"pond_id": p.ID(),
					"name":    ev.File.Name,
					"from":    ev.File.UploaderName,
				})
			}
		}
	}()
}

// watchAllJoinedPonds starts a background watch loop for every pond this
// device has joined (as opposed to hosted — see autoStartHosting).
func (s *Server) watchAllJoinedPonds() {
	ponds, err := client.ListJoinedPonds(s.opts.DataDir)
	if err != nil {
		return
	}
	for _, p := range ponds {
		s.watchPond(p.PondID)
	}
}

// watchPond starts (if not already running) a background loop that keeps
// pondID's online/inbox-count status fresh and turns pushed mail-room
// notifications into toasts. Safe to call more than once for the same pond
// (e.g. right after joining it).
func (s *Server) watchPond(pondID string) {
	s.statusMu.Lock()
	if s.watching[pondID] {
		s.statusMu.Unlock()
		return
	}
	s.watching[pondID] = true
	if s.status[pondID] == nil {
		s.status[pondID] = &pondStatus{}
	}
	s.statusMu.Unlock()

	go s.runWatch(pondID)
}

// runWatch reconnects with capped exponential backoff, same pattern as
// pond.Host.Run on the hosting side.
func (s *Server) runWatch(pondID string) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for s.bgCtx.Err() == nil {
		s.refreshHello(pondID)

		_ = client.PondWatchEvents(s.bgCtx, s.opts.ServerURL, pondID, s.opts.DataDir, func(ev protocol.PondEvent) {
			if ev.Type != protocol.PondEventInbox || ev.File == nil {
				return
			}
			s.statusMu.Lock()
			if st := s.status[pondID]; st != nil {
				st.InboxCount++
			}
			s.statusMu.Unlock()
			s.broker.publish(map[string]any{
				"type":    "pond_inbox",
				"pond_id": pondID,
				"name":    ev.File.Name,
				"from":    ev.File.UploaderName,
			})
		})

		s.setOnline(pondID, false)
		if s.bgCtx.Err() != nil {
			return
		}
		select {
		case <-s.bgCtx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// refreshHello does a one-off hello to confirm the pond is reachable and
// pick up its current inbox count, marking it online on success.
func (s *Server) refreshHello(pondID string) {
	resp, err := client.ConnectPond(s.bgCtx, s.opts.ServerURL, pondID, s.opts.DataDir)
	if err != nil {
		s.setOnline(pondID, false)
		return
	}
	s.statusMu.Lock()
	s.status[pondID] = &pondStatus{Online: true, InboxCount: resp.InboxCount}
	s.statusMu.Unlock()
}

func (s *Server) setOnline(pondID string, online bool) {
	s.statusMu.Lock()
	if st := s.status[pondID]; st != nil {
		st.Online = online
	}
	s.statusMu.Unlock()
}

func (s *Server) pondStatusSnapshot(pondID string) pondStatus {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if st := s.status[pondID]; st != nil {
		return *st
	}
	return pondStatus{}
}

func (s *Server) adjustInboxCount(pondID string, delta int) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	st := s.status[pondID]
	if st == nil {
		return
	}
	st.InboxCount += delta
	if st.InboxCount < 0 {
		st.InboxCount = 0
	}
}
