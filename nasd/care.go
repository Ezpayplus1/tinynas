package main

import (
	"errors"
	"net/http"
	"slices"
	"time"
)

// care is the regular round: restore points, SMART, data checks, notifications.
func (a *App) care() {
	const smartEvery = 6 * time.Hour
	var smartAt time.Time // It uses the monotonic clock, so setting the time doesn't disturb it
	var kept keptBackup
	time.Sleep(20 * time.Second)
	for ; ; time.Sleep(time.Minute) {
		a.mu.RLock()
		ready := a.fatal == ""
		a.mu.RUnlock()
		if !ready || a.closing.Load() {
			continue
		}
		if smartAt.IsZero() || time.Since(smartAt) >= smartEvery {
			smartAt = time.Now()
			a.smart.check(a.disks())
		}
		if p := a.pool.status(); p.State == "ok" {
			a.carePool(p, time.Now())
			a.careQuota()
			a.thumbs.care()
			if err := a.keepBackup(&kept); err != nil {
				logf("settings copy: %v", err)
			}
		}
		if a.op.TryLock() { // the pool state can change by itself, such as when copying to a new disk ends
			a.syncPlugins()
			a.op.Unlock()
		}
		a.checkAlerts()
	}
}

func (a *App) carePool(p PoolStatus, now time.Time) {
	a.scrub.load(now)
	if a.snaps.status().Running {
		return // never delete the restore point being restored from
	}
	snaps := listSnapshots()
	if len(snaps) == 0 || now.Sub(snaps[0]).Abs() >= time.Hour { // Abs: a clock that goes back must not stop new restore points
		if err := a.snaps.create(now, false); err != nil {
			logf("snapshot: %v", err)
		}
	}
	if err := a.snaps.reclaim(p); err != nil {
		logf("snapshot cleanup: %v", err)
	}
	if a.scrub.status().due(now) {
		if err := a.scrub.start(); err != nil {
			logf("scrub: %v", err)
		}
	}
}

func (a *App) alerts() []Alert {
	disks := a.disks()
	health := map[string]DiskHealth{}
	for _, d := range disks {
		if h, ok := a.smart.get(d); ok {
			health[diskKey(d)] = h
		}
	}
	return append(findAlerts(time.Now(), a.config().Pool != "", a.pool.status(), disks, health, a.scrub.status(), a.vpn.status()), slices.Concat(a.pluginAlerts(), a.shareAlerts(), a.releaseAlerts(), a.ups.alerts())...)
}

func (a *App) checkAlerts() {
	a.pruneDevices()
	a.notifier.update(time.Now(), a.alerts())
	a.app.announce(a.notifier.take(), time.Now())
	a.app.flush(time.Now(), a.lang(nil))
	a.notifier.flush(a.config().Notify, a.lang(nil))
}

func (a *App) careRoutes(m *http.ServeMux, post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	get := func(path string, h func(*http.Request) (any, error)) {
		m.HandleFunc("GET /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			if !a.authed(r) {
				deny(w)
				return
			}
			v, err := h(r)
			reply(w, v, err)
		})
	}
	needPool := func(h func(req) error) func(http.ResponseWriter, req) error {
		return locked(func(q req) error {
			if _, state, _ := a.pool.get(); state != "ok" {
				return errors.New("Storage isn't ready yet")
			}
			return h(q)
		})
	}
	get("snapshots", func(*http.Request) (any, error) {
		type snap struct {
			ID   string `json:"id"`
			Time int64  `json:"time"`
		}
		out := []snap{}
		for _, t := range listSnapshots() {
			out = append(out, snap{t.Format(snapLayout), t.Unix()})
		}
		return out, nil
	})
	get("snapshots/browse", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		rel, err := cleanRel(q.Get("path"))
		if err != nil {
			return nil, err
		}
		snap, err := openSnapShare(q.Get("snap"), q.Get("share"))
		if err != nil {
			return nil, err
		}
		defer snap.Close()
		live, err := openLive(q.Get("share"))
		if err == nil {
			defer live.Close()
		}
		ents, more, err := browse(snap, live, rel)
		return map[string]any{"entries": append([]SnapEntry{}, ents...), "more": more}, err
	})
	post("snapshot/create", false, needPool(func(req) error { return a.snaps.create(time.Now(), true) }))
	post("snapshot/delete", false, needPool(func(q req) error { return a.snaps.remove(q.Snap) }))
	post("snapshot/restore", false, needPool(func(q req) error { return a.snaps.restore(q.Snap, q.Share, q.Path, q.Label) }))
	post("scrub", false, needPool(func(q req) error {
		if q.Action == "cancel" {
			a.scrub.stop()
			return nil
		}
		return a.scrub.start()
	}))
	post("pool/clearerrors", false, needPool(func(req) error {
		return run(30*time.Second, "/bin/btrfs", "device", "stats", "-z", dataDir)
	}))
	post("health", false, locked(func(req) error {
		a.smart.check(a.disks())
		go a.checkAlerts()
		return nil
	}))
	post("notify", false, locked(func(q req) error {
		if err := checkServer(q.Server); err != nil {
			return err
		}
		err := a.update(false, func(c *Config) error {
			n := NotifyConfig{Enabled: q.Enabled, Server: q.Server, Topic: c.Notify.Topic}
			if !q.Enabled {
				n.Server = c.Notify.Server
			}
			if n.Topic == "" {
				n.Topic = newTopic()
			}
			c.Notify = n
			return nil
		})
		if err == nil && q.Enabled {
			a.notifier.resend()
			go a.checkAlerts()
		}
		return err
	}))
	post("notify/test", false, func(http.ResponseWriter, req) error {
		c := a.config().Notify
		if !c.Enabled {
			return errors.New("Notifications are not turned on yet")
		}
		return c.send(Alert{Title: "TinyNAS", Text: "Notifications work"}.in(a.lang(nil)))
	})
}
