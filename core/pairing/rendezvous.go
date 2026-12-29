package pairing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/tailcat-easy/tailcat-easy/core/version"
)

type rendezvousMood string

const (
	moodHappy  rendezvousMood = "happy"
	moodLonely rendezvousMood = "lonely"
	moodScary  rendezvousMood = "scary"
	moodErrory rendezvousMood = "errory"
)

type mailboxEvent struct {
	Side  string
	Phase string
	Body  string
}

type rawCtrlMsg struct {
	msgType string
	id      string
	raw     []byte
}

// rendezvousClient is a minimal, race-free Magic Wormhole Rendezvous WebSocket
// client. Unlike wormhole-william@v1.0.8's rendezvous.Client, its WebSocket
// handle is immutable once connected and Close waits for readLoop to exit
// before returning, preventing the upstream c.wsClient=nil data race and panic.
type rendezvousClient struct {
	url    string
	sideID string
	appID  string

	ws         *websocket.Conn
	readCancel context.CancelFunc
	readWG     sync.WaitGroup

	sendMu sync.Mutex

	mu          sync.Mutex
	notifyCh    chan struct{}
	ctrlMsgs    []rawCtrlMsg
	mailboxMsgs []mailboxEvent
	readErr     error
	nameplate   string
	mailboxID   string
	closed      bool
	closeOnce   sync.Once
}

func newRendezvousClient(url, sideID, appID string) *rendezvousClient {
	return &rendezvousClient{
		url:      url,
		sideID:   sideID,
		appID:    appID,
		notifyCh: make(chan struct{}),
	}
}

func (c *rendezvousClient) broadcastLocked() {
	close(c.notifyCh)
	c.notifyCh = make(chan struct{})
}

func (c *rendezvousClient) Connect(ctx context.Context) error {
	ws, _, err := websocket.Dial(ctx, c.url, nil)
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.url, err)
	}
	c.ws = ws

	readCtx, cancel := context.WithCancel(context.Background())
	c.readCancel = cancel
	c.readWG.Add(1)
	go c.readLoop(readCtx, ws)

	cleanupOnErr := func() {
		c.shutdownTransport()
	}

	var welcome struct {
		Welcome struct {
			Error string `json:"error"`
		} `json:"welcome"`
	}
	if err := c.waitCtrl(ctx, "welcome", "", &welcome); err != nil {
		cleanupOnErr()
		return err
	}
	if welcome.Welcome.Error != "" {
		cleanupOnErr()
		return fmt.Errorf("rendezvous server error: %s", welcome.Welcome.Error)
	}

	bindID, err := randHex(2)
	if err != nil {
		cleanupOnErr()
		return err
	}
	bindReq := struct {
		Type          string   `json:"type"`
		ID            string   `json:"id"`
		Side          string   `json:"side"`
		AppID         string   `json:"appid"`
		ClientVersion []string `json:"client_version"`
	}{
		Type:          "bind",
		ID:            bindID,
		Side:          c.sideID,
		AppID:         c.appID,
		ClientVersion: []string{"tailcat-easy", version.Current()},
	}
	if err := c.sendAndWaitAck(ctx, bindID, bindReq); err != nil {
		cleanupOnErr()
		return err
	}
	return nil
}

func (c *rendezvousClient) readLoop(ctx context.Context, ws *websocket.Conn) {
	defer c.readWG.Done()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			c.mu.Lock()
			if c.readErr == nil {
				c.readErr = fmt.Errorf("rendezvous ws read: %w", err)
			}
			c.broadcastLocked()
			c.mu.Unlock()
			return
		}

		var env struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Side  string `json:"side"`
			Phase string `json:"phase"`
			Body  string `json:"body"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			c.mu.Lock()
			if c.readErr == nil {
				c.readErr = fmt.Errorf("rendezvous json unmarshal: %w", err)
			}
			c.broadcastLocked()
			c.mu.Unlock()
			return
		}

		c.mu.Lock()
		if env.Type == "message" {
			if env.Side != c.sideID {
				c.mailboxMsgs = append(c.mailboxMsgs, mailboxEvent{
					Side:  env.Side,
					Phase: env.Phase,
					Body:  env.Body,
				})
				c.broadcastLocked()
			}
		} else {
			buf := make([]byte, len(raw))
			copy(buf, raw)
			c.ctrlMsgs = append(c.ctrlMsgs, rawCtrlMsg{
				msgType: env.Type,
				id:      env.ID,
				raw:     buf,
			})
			c.broadcastLocked()
		}
		c.mu.Unlock()
	}
}

func (c *rendezvousClient) waitCtrl(ctx context.Context, wantType, wantID string, dst any) error {
	for {
		c.mu.Lock()
		for i, m := range c.ctrlMsgs {
			if m.msgType == "error" {
				c.ctrlMsgs = append(c.ctrlMsgs[:i], c.ctrlMsgs[i+1:]...)
				c.mu.Unlock()
				var srvErr struct {
					Error string `json:"error"`
				}
				_ = json.Unmarshal(m.raw, &srvErr)
				if srvErr.Error != "" {
					return fmt.Errorf("rendezvous server error: %s", srvErr.Error)
				}
				return errors.New("rendezvous server returned error")
			}
			if m.msgType == wantType && (wantID == "" || m.id == wantID) {
				c.ctrlMsgs = append(c.ctrlMsgs[:i], c.ctrlMsgs[i+1:]...)
				c.mu.Unlock()
				if dst != nil {
					if err := json.Unmarshal(m.raw, dst); err != nil {
						return fmt.Errorf("decode %s: %w", wantType, err)
					}
				}
				return nil
			}
		}
		if c.readErr != nil {
			err := c.readErr
			c.mu.Unlock()
			return err
		}
		ch := c.notifyCh
		c.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *rendezvousClient) sendAndWaitAck(ctx context.Context, id string, msg any) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	if err := wsjson.Write(ctx, c.ws, msg); err != nil {
		return err
	}
	return c.waitCtrl(ctx, "ack", id, nil)
}

func (c *rendezvousClient) CreateMailbox(ctx context.Context) (string, error) {
	allocID, err := randHex(2)
	if err != nil {
		return "", err
	}
	allocReq := struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}{Type: "allocate", ID: allocID}
	if err := c.sendAndWaitAck(ctx, allocID, allocReq); err != nil {
		return "", err
	}

	var allocResp struct {
		Nameplate string `json:"nameplate"`
	}
	if err := c.waitCtrl(ctx, "allocated", "", &allocResp); err != nil {
		return "", err
	}

	if err := c.claimAndOpen(ctx, allocResp.Nameplate); err != nil {
		return "", err
	}
	return allocResp.Nameplate, nil
}

func (c *rendezvousClient) AttachMailbox(ctx context.Context, nameplate string) error {
	return c.claimAndOpen(ctx, nameplate)
}

func (c *rendezvousClient) claimAndOpen(ctx context.Context, nameplate string) error {
	claimID, err := randHex(2)
	if err != nil {
		return err
	}
	claimReq := struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Nameplate string `json:"nameplate"`
	}{Type: "claim", ID: claimID, Nameplate: nameplate}
	if err := c.sendAndWaitAck(ctx, claimID, claimReq); err != nil {
		return err
	}

	var claimResp struct {
		Mailbox string `json:"mailbox"`
	}
	if err := c.waitCtrl(ctx, "claimed", "", &claimResp); err != nil {
		return err
	}

	c.mu.Lock()
	c.nameplate = nameplate
	c.mailboxID = claimResp.Mailbox
	c.mu.Unlock()

	openID, err := randHex(2)
	if err != nil {
		return err
	}
	openReq := struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Mailbox string `json:"mailbox"`
	}{Type: "open", ID: openID, Mailbox: claimResp.Mailbox}
	return c.sendAndWaitAck(ctx, openID, openReq)
}

func (c *rendezvousClient) AddMessage(ctx context.Context, phase, body string) error {
	id, err := randHex(2)
	if err != nil {
		return err
	}
	addReq := struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		Phase string `json:"phase"`
		Body  string `json:"body"`
	}{Type: "add", ID: id, Phase: phase, Body: body}
	return c.sendAndWaitAck(ctx, id, addReq)
}

func (c *rendezvousClient) ReadMessage(ctx context.Context) (mailboxEvent, error) {
	for {
		c.mu.Lock()
		if len(c.mailboxMsgs) > 0 {
			ev := c.mailboxMsgs[0]
			c.mailboxMsgs = c.mailboxMsgs[1:]
			np := c.nameplate
			c.nameplate = ""
			c.mu.Unlock()

			// Release nameplate as soon as the peer has joined and sent a message.
			if np != "" {
				_ = c.releaseNameplate(ctx, np)
			}
			return ev, nil
		}
		if c.readErr != nil {
			err := c.readErr
			c.mu.Unlock()
			return mailboxEvent{}, err
		}
		ch := c.notifyCh
		c.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return mailboxEvent{}, ctx.Err()
		}
	}
}

func (c *rendezvousClient) releaseNameplate(ctx context.Context, nameplate string) error {
	id, err := randHex(2)
	if err != nil {
		return err
	}
	req := struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Nameplate string `json:"nameplate"`
	}{Type: "release", ID: id, Nameplate: nameplate}
	if err := c.sendAndWaitAck(ctx, id, req); err != nil {
		return err
	}
	return c.waitCtrl(ctx, "released", "", nil)
}

func (c *rendezvousClient) Close(ctx context.Context, mood rendezvousMood) error {
	if mood == "" {
		mood = moodHappy
	}
	var closeErr error
	c.closeOnce.Do(func() {
		defer c.shutdownTransport()

		c.mu.Lock()
		mailboxID := c.mailboxID
		c.closed = true
		c.mu.Unlock()

		if c.ws == nil || mailboxID == "" {
			return
		}
		id, err := randHex(2)
		if err != nil {
			closeErr = err
			return
		}
		closeReq := struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Mailbox string `json:"mailbox"`
			Mood    string `json:"mood"`
		}{
			Type:    "close",
			ID:      id,
			Mailbox: mailboxID,
			Mood:    string(mood),
		}
		if err := c.sendAndWaitAck(ctx, id, closeReq); err != nil {
			closeErr = err
			return
		}
		closeErr = c.waitCtrl(ctx, "closed", "", nil)
	})
	return closeErr
}

func (c *rendezvousClient) shutdownTransport() {
	if c.readCancel != nil {
		c.readCancel()
	}
	if c.ws != nil {
		_ = c.ws.Close(websocket.StatusNormalClosure, "")
	}
	c.readWG.Wait()
}
