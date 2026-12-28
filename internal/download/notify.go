package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const notifyFile = "notifications.json"
const maxPending = 128

// All destination fields are write-only. Webhook URLs often contain credentials.
type Destinations struct {
	Ntfy, Webhook             bool
	Server, Topic, Token, URL string
}
type NotifyStatus struct {
	Ntfy, Webhook, HasToken bool
	NtfyHTTP, WebhookHTTP   bool
	Dropped                 uint64
}
type Event struct {
	ID, Type, Message string
	Model, Commit     string `json:",omitempty"`
}
type occurrence struct {
	key, value string
	event      Event
}
type delivery struct {
	Channel, Version string
	Event            Event
}
type Notifier struct {
	c            *Catalog
	config       atomic.Pointer[Destinations]
	save         sync.Mutex
	client       http.Client
	lanClient    http.Client
	inbox        chan occurrence
	wake, remind chan struct{}
	dropped      atomic.Uint64
	ctx          context.Context
	stop         context.CancelFunc
	wg           sync.WaitGroup
	retry        time.Duration
}

var topicName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var ErrDestination = errors.New("invalid notification destination")
var ErrDelivery = errors.New("notification delivery failed")

// HTTP is limited both by the configured host and by the address actually
// dialed. A LAN suffix alone cannot authorize a public DNS answer.
var lanName = regexp.MustCompile(`(?i)^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+(local|lan|home\.arpa)$`)
var interfaceName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,15}$`)

func notificationIP(ip netip.Addr, lanOnly bool) bool {
	if !lanOnly {
		return ip.Zone() == "" && ip.Unmap().IsGlobalUnicast()
	}
	// A scoped IPv6 link-local literal may need an outgoing interface.
	if zone := ip.Zone(); zone != "" {
		return ip.IsLinkLocalUnicast() && interfaceName.MatchString(zone)
	}
	ip = ip.Unmap()
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func validURL(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return false
	}
	if origin && (u.Path != "" || u.RawQuery != "" || u.ForceQuery) {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	bracketed := strings.HasPrefix(u.Host, "[")
	if ip, err := netip.ParseAddr(host); err == nil {
		return bracketed == ip.Is6() && notificationIP(ip, u.Scheme == "http")
	}
	if bracketed || strings.ContainsAny(host, ":%") {
		return false
	}
	host = strings.TrimSuffix(host, ".")
	return u.Scheme == "https" || len(host) <= 253 && lanName.MatchString(host)
}

func notificationDial(ctx context.Context, network, addr string, lanOnly bool) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, ErrDestination
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, ErrDestination
	}
	for _, ip := range ips {
		if !notificationIP(ip, lanOnly) {
			continue
		}
		var d net.Dialer
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrDestination
}

// Separate transports keep the HTTP address policy independent of port
// numbers and preserve normal certificate checks for HTTPS.
func notificationClient(lanOnly bool) http.Client {
	return http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return notificationDial(ctx, network, addr, lanOnly)
			},
			IdleConnTimeout: 30 * time.Second,
			MaxIdleConns:    2,
		},
	}
}

func (d Destinations) valid() bool {
	return (!d.Ntfy || validURL(d.Server, true) && topicName.MatchString(d.Topic) && len(d.Token) <= 4096 && !strings.ContainsAny(d.Token, " \t\r\n")) && (!d.Webhook || validURL(d.URL, false))
}

func newNotifier(c *Catalog) *Notifier {
	n := &Notifier{c: c, inbox: make(chan occurrence, maxPending), wake: make(chan struct{}, 1), remind: make(chan struct{}, 1), retry: 5 * time.Second}
	n.client = notificationClient(false)
	n.lanClient = notificationClient(true)
	n.config.Store(&Destinations{})
	n.ctx, n.stop = context.WithCancel(context.Background())
	return n
}

func (n *Notifier) start() {
	f, err := openRegular(n.c.dir, notifyFile, unix.O_RDONLY)
	if err == nil {
		var d Destinations
		st, e := f.Stat()
		if e == nil && st.Mode().Perm()&0077 == 0 && st.Size() <= 65536 && json.NewDecoder(io.LimitReader(f, 65536)).Decode(&d) == nil && d.valid() {
			n.config.Store(&d)
		} else {
			log.Print("Notifications disabled. Check the private settings file.")
		}
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Print("Notifications disabled. Check appdata permissions.")
	}
	n.wg.Go(n.collect)
	n.wg.Go(n.sendPending)
	n.reschedule()
}

func (n *Notifier) close() {
	n.stop()
	n.wg.Wait()
	n.client.CloseIdleConnections()
	n.lanClient.CloseIdleConnections()
}

func (n *Notifier) Status() NotifyStatus {
	d := n.config.Load()
	ntfyScheme, _, _ := strings.Cut(d.Server, ":")
	webhookScheme, _, _ := strings.Cut(d.URL, ":")
	return NotifyStatus{
		Ntfy: d.Ntfy, Webhook: d.Webhook, HasToken: d.Token != "", Dropped: n.dropped.Load(),
		NtfyHTTP:    strings.EqualFold(ntfyScheme, "http"),
		WebhookHTTP: strings.EqualFold(webhookScheme, "http"),
	}
}

func (n *Notifier) Configure(d Destinations, clearToken bool) error {
	n.save.Lock()
	defer n.save.Unlock()
	old := n.config.Load()
	if !d.Ntfy {
		d.Server, d.Topic, d.Token = "", "", ""
	} else {
		d.Server = strings.TrimSuffix(d.Server, "/")
		if d.Server == "" && d.Topic == "" {
			d.Server, d.Topic = old.Server, old.Topic
		}
		// Never forward an old credential to an edited endpoint.
		if clearToken {
			d.Token = ""
		} else if d.Token == "" && d.Server == old.Server && d.Topic == old.Topic {
			d.Token = old.Token
		}
	}
	if !d.Webhook {
		d.URL = ""
	} else if d.URL == "" {
		d.URL = old.URL
	}
	if !d.valid() {
		return ErrDestination
	}
	dir := n.c.dir
	temp := ".notify-" + randomID()
	f, err := openChild(dir, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	fd := int(dir.Fd())
	defer unix.Unlinkat(fd, temp, 0)
	if err = json.NewEncoder(f).Encode(d); err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = unix.Renameat(fd, temp, fd, notifyFile)
	}
	if err != nil {
		return err
	}
	n.config.Store(&d)
	n.reschedule()
	return dir.Sync()
}

func (n *Notifier) Test(ctx context.Context) error {
	d := n.config.Load()
	if !d.Ntfy && !d.Webhook {
		return ErrDestination
	}
	e := Event{ID: randomID(), Type: "test", Message: "Test from HF Model Manager."}
	ok := true
	for _, ch := range d.channels() {
		if !n.send(ctx, d, ch, e) {
			ok = false
		}
	}
	if !ok {
		return ErrDelivery
	}
	return nil
}

func (d Destinations) channels() []string {
	var channels []string
	if d.Ntfy {
		channels = append(channels, "ntfy")
	}
	if d.Webhook {
		channels = append(channels, "webhook")
	}
	return channels
}

func (d Destinations) version(channel string) string {
	target := d.URL
	if channel == "ntfy" {
		target = d.Server + "/" + d.Topic
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(target)))
}

func (n *Notifier) send(ctx context.Context, d *Destinations, channel string, e Event) bool {
	target := d.URL
	body, _ := json.Marshal(e)
	if channel == "ntfy" {
		target = d.Server + "/" + d.Topic
		text := e.Message
		if e.Model != "" {
			text += " " + e.Model
		}
		if e.Commit != "" {
			text += " (" + e.Commit + ")"
		}
		body = []byte(text)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Idempotency-Key", e.ID)
	if channel == "ntfy" {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("Title", "HF Model Manager")
		if d.Token != "" {
			req.Header.Set("Authorization", "Bearer "+d.Token)
		}
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &n.client
	if req.URL.Scheme == "http" {
		client = &n.lanClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (n *Notifier) reschedule() {
	if n != nil {
		signal(n.remind)
	}
}

func (n *Notifier) drop() { n.dropped.Add(1); signal(n.wake) }

// Job paths only try a buffered send. Database work, network requests,
// retry deadlines and drop logging all belong to independent workers.
func (n *Notifier) publish(key, value string, e Event) {
	if n == nil {
		return
	}
	d := n.config.Load()
	if !d.Ntfy && !d.Webhook {
		return
	}
	select {
	case n.inbox <- occurrence{key, value, e}:
	default:
		n.drop()
	}
}

func (n *Notifier) record(o occurrence) error {
	d := n.config.Load()
	return n.c.write(func(tx *sql.Tx) error {
		r, err := tx.Exec(`INSERT INTO event_keys VALUES(?,?) ON CONFLICT(id) DO UPDATE SET occurrence=excluded.occurrence WHERE occurrence!=excluded.occurrence`, o.key, o.value)
		if err != nil {
			return err
		}
		count, err := r.RowsAffected()
		if err != nil || count == 0 || o.event.Type == "" {
			return err
		}
		o.event.ID = randomID()
		for _, channel := range d.channels() {
			raw, err := json.Marshal(delivery{channel, d.version(channel), o.event})
			if err != nil {
				return err
			}
			r, err := tx.Exec("INSERT INTO outbox(payload,due) SELECT ?,0 WHERE (SELECT count(*) FROM outbox)<?", raw, maxPending)
			if err != nil {
				return err
			}
			if k, _ := r.RowsAffected(); k == 0 {
				n.drop()
			}
		}
		return nil
	})
}

func (n *Notifier) collect() {
	var deadline <-chan time.Time
	for {
		select {
		case <-n.ctx.Done():
			for {
				select {
				case o := <-n.inbox:
					_ = n.record(o)
				default:
					return
				}
			}
		case o := <-n.inbox:
			if n.record(o) != nil {
				n.drop()
			}
			signal(n.wake)
		case <-n.remind:
			deadline = n.reminders()
		case <-deadline:
			deadline = n.reminders()
		}
	}
}

func (n *Notifier) sendPending() {
	var logged uint64
	for n.ctx.Err() == nil {
		if count := n.dropped.Load(); count > logged {
			log.Printf("Dropped notifications since startup: %d", count)
			logged = count
		}
		var id, due int64
		var raw []byte
		var attempt int
		err := n.c.db.QueryRow("SELECT id,payload,attempts,due FROM outbox ORDER BY due,id LIMIT 1").Scan(&id, &raw, &attempt, &due)
		var timer <-chan time.Time
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			timer = time.After(time.Minute)
		case due > time.Now().UnixMilli():
			timer = time.After(time.Until(time.UnixMilli(due)))
		default:
			var item delivery
			d := n.config.Load()
			enabled := json.Unmarshal(raw, &item) == nil && item.Version == d.version(item.Channel) && (item.Channel == "webhook" && d.Webhook || item.Channel == "ntfy" && d.Ntfy)
			sent := enabled && n.send(n.ctx, d, item.Channel, item.Event)
			if !sent && n.ctx.Err() != nil {
				return
			}
			if sent || !enabled || attempt >= 2 {
				_, err = n.c.db.Exec("DELETE FROM outbox WHERE id=?", id)
				if !sent {
					n.drop()
				}
			} else {
				next := time.Now().Add(n.retry << attempt)
				_, err = n.c.db.Exec("UPDATE outbox SET attempts=attempts+1,due=? WHERE id=?", next.UnixMilli(), id)
			}
			if err == nil {
				continue
			}
			timer = time.After(time.Minute)
		}
		select {
		case <-n.ctx.Done():
			return
		case <-timer:
		case <-n.wake:
		}
	}
}

// Compute the next deadline on state changes, not by polling or requiring
// an open browser. Read only current-library snapshots, never the share.
func (n *Notifier) reminders() <-chan time.Time {
	if len(n.config.Load().channels()) == 0 {
		return nil
	}
	days := 7
	var raw []byte
	if err := n.c.db.QueryRow("SELECT settings FROM update_settings").Scan(&raw); err == nil {
		var s Schedule
		if json.Unmarshal(raw, &s) == nil && s.ReminderDays > 0 {
			days = s.ReminderDays
		}
	}
	rows, err := n.c.db.Query(`SELECT snapshot FROM jobs WHERE library=(SELECT library FROM pairing) AND json_extract(CAST(snapshot AS TEXT),'$.State')='staged'`)
	if err != nil {
		return time.After(time.Minute)
	}
	defer rows.Close()
	var next time.Time
	for rows.Next() {
		var j Job
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &j) != nil || j.Base == nil {
			continue
		}
		due := j.StagedAt.AddDate(0, 0, days)
		if time.Until(due) <= 0 {
			n.publish("reminder:"+j.ID, "sent", Event{Type: "staged_reminder", Model: j.Base.Folder, Commit: j.Revision.SHA, Message: "Staged files are waiting. Review, swap or discard them."})
		} else if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	if next.IsZero() {
		return nil
	}
	return time.After(time.Until(next))
}

func (c *Catalog) reportEvent(r Report) {
	key := "verify:" + r.Folder
	if len(r.Bad) == 0 && r.Problem == "" {
		c.notifications.publish(key, "ok", Event{})
		return
	}
	raw, _ := json.Marshal(r.Bad)
	c.notifications.publish(key, fmt.Sprintf("%s:%x", r.SHA, sha256.Sum256(append(raw, r.Problem...))), Event{Type: "verify_failed", Model: r.Folder, Commit: r.SHA, Message: "Verification failed. Review the files in Recovery."})
}

func (n *Notifier) storage(missing bool) {
	if missing {
		n.publish("storage", "missing", Event{Type: "storage_missing", Message: "The models library is unavailable. Check storage."})
	} else {
		n.publish("storage", "online", Event{})
	}
}

// TokenRejected accepts only an opaque credential generation identifier
// from the Hub token manager, never the token itself.
func (n *Notifier) TokenRejected(generation string) {
	n.publish("token", generation, rejectionEvent())
}

func rejectionEvent() Event {
	return Event{Type: "token_rejected", Message: "Hugging Face rejected a token. Check your credentials in Settings."}
}

// A recovered journal and a live swap error refer to the same interruption.
func (n *Notifier) interrupted(j Job) {
	if j.Journal != nil {
		n.publish("swap:"+j.ID, j.Journal.Token, Event{
			Type: "swap_interrupted", Model: modelDir(j.Revision), Commit: j.Revision.SHA,
			Message: "Swap interrupted. Keep clients closed and review Updates.",
		})
	}
}

func (n *Notifier) job(j Job) {
	if n == nil {
		return
	}
	e := Event{Model: modelDir(j.Revision), Commit: j.Revision.SHA}
	switch j.State {
	case Complete, Staged:
		e.Type, e.Message = "download_finished", "Download finished."
		if j.State == Staged {
			e.Message = "Download verified and ready to swap."
			n.reschedule()
		}
		n.publish("finished:"+j.ID, "sent", e)
	case Failed, Recovery:
		e.Type, e.Message = "download_failed", "Download failed. Review Downloads."
		n.publish("failed:"+j.ID, fmt.Sprint(j.Failures), e)
	}
}
