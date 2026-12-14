package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// App ties the WhatsApp client, the local store and the UI together.
// cli is nil in --demo mode.
type App struct {
	ctx    context.Context
	cli    *whatsmeow.Client
	st     *Store
	log    zerolog.Logger
	noRead bool

	ui     atomic.Pointer[UI]
	status atomic.Value // string

	namesMu sync.Mutex
	names   map[string]string
}

func NewApp(ctx context.Context, cli *whatsmeow.Client, st *Store, log zerolog.Logger) *App {
	a := &App{ctx: ctx, cli: cli, st: st, log: log, names: map[string]string{}}
	a.status.Store("connecting")
	return a
}

func (a *App) setStatus(s string) {
	a.status.Store(s)
	a.refresh("")
}

func (a *App) Status() string { return a.status.Load().(string) }

// refresh asks the UI (if it is already running) to reload lists and, if chat
// is the open one, its messages.
func (a *App) refresh(chat string) {
	if u := a.ui.Load(); u != nil {
		u.requestRefresh(chat)
	}
}

func (a *App) forgetNames() {
	a.namesMu.Lock()
	a.names = map[string]string{}
	a.namesMu.Unlock()
}

// ---------------------------------------------------------------- events

func (a *App) handle(evt any) {
	switch e := evt.(type) {
	case *events.Message:
		chat, isNew := a.storeMessage(a.st.db, e, types.EmptyJID, true)
		if chat != "" && isNew {
			a.refresh(chat)
		}
	case *events.HistorySync:
		a.handleHistory(e)
	case *events.Connected:
		a.setStatus("online")
		go a.syncGroups()
	case *events.OfflineSyncCompleted:
		a.refresh("")
	case *events.Disconnected:
		a.setStatus("reconnecting")
	case *events.KeepAliveTimeout:
		a.setStatus("unstable link")
	case *events.KeepAliveRestored:
		a.setStatus("online")
	case *events.LoggedOut:
		a.setStatus("logged out: run wtail --logout and pair again")
	case *events.StreamReplaced:
		a.setStatus("session opened elsewhere")
	case *events.TemporaryBan:
		a.setStatus("temporary ban: " + e.String())
	case *events.ConnectFailure:
		a.setStatus(fmt.Sprintf("connect failure (%d)", e.Reason))
	case *events.Contact, *events.PushName, *events.BusinessName:
		a.forgetNames()
		a.refresh("")
	case *events.GroupInfo:
		if e.Name != nil {
			_ = a.st.UpsertChat(e.JID.String(), true, e.Name.Name, 0, 0)
			a.refresh("")
		}
	case *events.JoinedGroup:
		_ = a.st.UpsertChat(e.JID.String(), true, e.GroupInfo.Name, time.Now().Unix(), 0)
		a.refresh("")
	}
}

func (a *App) syncGroups() {
	groups, err := a.cli.GetJoinedGroups(a.ctx)
	if err != nil {
		a.log.Warn().Err(err).Msg("fetching joined groups")
		return
	}
	_ = a.st.Tx(func(q execer) error {
		for _, g := range groups {
			if err := upsertChat(q, g.JID.String(), true, g.Name, 0, 0); err != nil {
				return err
			}
		}
		return nil
	})
	a.refresh("")
}

func (a *App) handleHistory(e *events.HistorySync) {
	convs := e.Data.GetConversations()
	if len(convs) == 0 {
		a.forgetNames()
		a.refresh("")
		return
	}
	a.setStatus(fmt.Sprintf("syncing history (+%d chats)", len(convs)))
	err := a.st.Tx(func(q execer) error {
		for _, conv := range convs {
			raw, err := types.ParseJID(conv.GetID())
			if err != nil || skipChat(raw) {
				continue
			}
			chat := raw
			if pn, err := types.ParseJID(conv.GetPnJID()); err == nil && pn.Server == types.DefaultUserServer {
				chat = pn
			}
			chat = a.canonicalUser(chat)

			ts := int64(conv.GetConversationTimestamp())
			if ts == 0 {
				ts = int64(conv.GetLastMsgTimestamp())
			}
			isGroup := chat.Server == types.GroupServer
			name := conv.GetName()
			if !isGroup {
				name = "" // DM names come from the contact store
			}
			unread := int(conv.GetUnreadCount())
			if err := upsertChat(q, chat.String(), isGroup, name, ts, 0); err != nil {
				return err
			}
			if unread > 0 {
				if _, err := q.Exec(`UPDATE chats SET unread = ? WHERE jid = ?`, unread, chat.String()); err != nil {
					return err
				}
			}

			var parsed []*events.Message
			for _, hm := range conv.GetMessages() {
				evt, err := a.cli.ParseWebMessage(raw, hm.GetMessage())
				if err != nil {
					continue
				}
				parsed = append(parsed, evt)
			}
			// The newest `unread` incoming messages stay unread, so opening the
			// chat sends their read receipts like the phone would.
			sort.Slice(parsed, func(i, j int) bool { return parsed[i].Info.Timestamp.After(parsed[j].Info.Timestamp) })
			left := unread
			for _, evt := range parsed {
				read := true
				if !evt.Info.IsFromMe && left > 0 {
					read = false
					left--
				}
				a.storeMessageRead(q, evt, chat, false, read)
			}
		}
		return nil
	})
	if err != nil {
		a.log.Error().Err(err).Msg("storing history sync")
	}
	a.forgetNames()
	a.setStatus("online")
}

// skipChat drops statuses, broadcast lists and channels: only chats and groups.
func skipChat(j types.JID) bool {
	return j.Server == types.BroadcastServer || j.Server == types.NewsletterServer || j.IsEmpty()
}

// canonicalUser maps a hidden LID to its phone-number JID when the mapping is
// known, so one person is one chat no matter how WhatsApp addressed them.
func (a *App) canonicalUser(j types.JID) types.JID {
	j = j.ToNonAD()
	if j.Server == types.HiddenUserServer && a.cli != nil {
		if pn, err := a.cli.Store.LIDs.GetPNForLID(a.ctx, j); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return j
}

func (a *App) storeMessage(q execer, e *events.Message, chatOverride types.JID, live bool) (string, bool) {
	return a.storeMessageRead(q, e, chatOverride, live, false)
}

// storeMessageRead turns a WhatsApp event into a stored line. It returns the
// canonical chat JID and whether anything changed.
func (a *App) storeMessageRead(q execer, e *events.Message, chatOverride types.JID, live, read bool) (string, bool) {
	info := e.Info
	if skipChat(info.Chat) {
		return "", false
	}

	chat := chatOverride
	if chat.IsEmpty() {
		chat = info.Chat.ToNonAD()
		if !info.IsGroup && chat.Server == types.HiddenUserServer {
			switch {
			case !info.IsFromMe && info.SenderAlt.Server == types.DefaultUserServer:
				chat = info.SenderAlt.ToNonAD()
			case info.IsFromMe && info.RecipientAlt.Server == types.DefaultUserServer:
				chat = info.RecipientAlt.ToNonAD()
			default:
				chat = a.canonicalUser(chat)
			}
		}
	}
	sender := info.Sender.ToNonAD()
	if sender.Server == types.HiddenUserServer {
		if info.SenderAlt.Server == types.DefaultUserServer {
			sender = info.SenderAlt.ToNonAD()
		} else {
			sender = a.canonicalUser(sender)
		}
	}
	chatStr := chat.String()

	msg := e.Message
	if pm := msg.GetProtocolMessage(); pm != nil {
		target := pm.GetKey().GetID()
		switch pm.GetType() {
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			if text, ok := extractText(pm.GetEditedMessage()); ok {
				_ = updateText(q, chatStr, target, text+" (edited)")
				return chatStr, true
			}
		case waE2E.ProtocolMessage_REVOKE:
			_ = updateText(q, chatStr, target, "[deleted]")
			return chatStr, true
		}
		return "", false
	}

	text, ok := extractText(msg)
	if !ok {
		return "", false
	}
	if e.IsViewOnce {
		text = "[view once] " + text
	}

	m := Msg{
		Chat:      chatStr,
		ID:        info.ID,
		Sender:    sender.String(),
		RawChat:   info.Chat.ToNonAD().String(),
		RawSender: info.Sender.ToNonAD().String(),
		PushName:  info.PushName,
		FromMe:    info.IsFromMe,
		TS:        info.Timestamp.Unix(),
		Text:      text,
		Read:      read || info.IsFromMe,
	}
	isNew, err := insertMsg(q, m)
	if err != nil {
		a.log.Error().Err(err).Str("chat", chatStr).Msg("storing message")
		return "", false
	}
	if !isNew {
		return chatStr, false
	}
	unread := 0
	if live && !info.IsFromMe {
		unread = 1
		if u := a.ui.Load(); u != nil && u.isOpen(chatStr) {
			unread = 0 // the chat is on screen; it gets marked read on refresh
		}
	}
	if err := upsertChat(q, chatStr, info.IsGroup, "", m.TS, unread); err != nil {
		a.log.Error().Err(err).Msg("updating chat")
	}
	return chatStr, true
}

// extractText reduces any message type to one line. ok=false means "nothing to show".
func extractText(m *waE2E.Message) (string, bool) {
	if m == nil {
		return "", false
	}
	switch {
	case m.GetConversation() != "":
		return m.GetConversation(), true
	case m.ExtendedTextMessage != nil:
		return m.GetExtendedTextMessage().GetText(), true
	case m.ImageMessage != nil:
		return withCaption("[image]", m.GetImageMessage().GetCaption()), true
	case m.VideoMessage != nil:
		tag := "[video]"
		if m.GetVideoMessage().GetGifPlayback() {
			tag = "[gif]"
		}
		return withCaption(tag, m.GetVideoMessage().GetCaption()), true
	case m.PtvMessage != nil:
		return "[video note]", true
	case m.AudioMessage != nil:
		tag := "audio"
		if m.GetAudioMessage().GetPTT() {
			tag = "voice"
		}
		return fmt.Sprintf("[%s %s]", tag, clock(m.GetAudioMessage().GetSeconds())), true
	case m.DocumentMessage != nil:
		d := m.GetDocumentMessage()
		return withCaption("[file "+d.GetFileName()+"]", d.GetCaption()), true
	case m.StickerMessage != nil:
		return "[sticker]", true
	case m.LocationMessage != nil:
		l := m.GetLocationMessage()
		return strings.TrimSpace(fmt.Sprintf("[location %.5f,%.5f] %s", l.GetDegreesLatitude(), l.GetDegreesLongitude(), l.GetName())), true
	case m.LiveLocationMessage != nil:
		return "[live location]", true
	case m.ContactMessage != nil:
		return "[contact " + m.GetContactMessage().GetDisplayName() + "]", true
	case m.ContactsArrayMessage != nil:
		return "[contacts]", true
	case m.PollCreationMessage != nil:
		return pollText(m.GetPollCreationMessage()), true
	case m.PollCreationMessageV2 != nil:
		return pollText(m.GetPollCreationMessageV2()), true
	case m.PollCreationMessageV3 != nil:
		return pollText(m.GetPollCreationMessageV3()), true
	case m.ReactionMessage != nil:
		r := m.GetReactionMessage().GetText()
		if r == "" {
			return "", false // reaction removed
		}
		return "[reacted " + r + "]", true
	case m.EventMessage != nil:
		return "[event " + m.GetEventMessage().GetName() + "]", true
	}
	return "", false
}

func pollText(p *waE2E.PollCreationMessage) string {
	opts := make([]string, 0, len(p.GetOptions()))
	for _, o := range p.GetOptions() {
		opts = append(opts, o.GetOptionName())
	}
	return fmt.Sprintf("[poll] %s (%s)", p.GetName(), strings.Join(opts, " / "))
}

func withCaption(tag, caption string) string {
	if caption == "" {
		return tag
	}
	return tag + " " + caption
}

func clock(sec uint32) string { return fmt.Sprintf("%d:%02d", sec/60, sec%60) }

// ---------------------------------------------------------------- names

// Name resolves a JID to the best known display name.
func (a *App) Name(jid, pushName string) string {
	key := jid + "|" + pushName
	a.namesMu.Lock()
	if n, ok := a.names[key]; ok {
		a.namesMu.Unlock()
		return n
	}
	a.namesMu.Unlock()

	n := a.resolveName(jid, pushName)
	a.namesMu.Lock()
	a.names[key] = n
	a.namesMu.Unlock()
	return n
}

func (a *App) resolveName(jidStr, pushName string) string {
	j, err := types.ParseJID(jidStr)
	if err != nil {
		return jidStr
	}
	if a.cli != nil {
		if c, err := a.cli.Store.Contacts.GetContact(a.ctx, j); err == nil && c.Found {
			for _, n := range []string{c.FullName, c.FirstName, c.PushName, c.BusinessName} {
				if n != "" {
					return n
				}
			}
		}
	}
	if pushName != "" {
		return pushName
	}
	if j.Server == types.DefaultUserServer {
		return "+" + j.User
	}
	return j.User
}

// ChatName is what the chat lists show.
func (a *App) ChatName(c Chat) string {
	if c.IsGroup {
		if c.Name != "" {
			return c.Name
		}
		return "group " + strings.SplitN(c.JID, "@", 2)[0]
	}
	return a.Name(c.JID, c.Name)
}

func (a *App) OwnJID() string {
	if a.cli == nil || a.cli.Store.ID == nil {
		return "me@demo"
	}
	return a.cli.Store.ID.ToNonAD().String()
}

// anon turns a JID into a stable 10-char hex tag, for incognito mode.
func anon(jid string) string {
	sum := sha1.Sum([]byte(jid))
	return hex.EncodeToString(sum[:5])
}

// ---------------------------------------------------------------- actions

func (a *App) Send(chat, text string) error {
	ts := time.Now()
	id := fmt.Sprintf("local-%d", ts.UnixNano())
	if a.cli != nil {
		to, err := types.ParseJID(chat)
		if err != nil {
			return err
		}
		resp, err := a.cli.SendMessage(a.ctx, to, &waE2E.Message{Conversation: proto.String(text)})
		if err != nil {
			return err
		}
		id, ts = resp.ID, resp.Timestamp
	}
	own := a.OwnJID()
	if _, err := a.st.InsertMsg(Msg{Chat: chat, ID: id, Sender: own, RawChat: chat, RawSender: own,
		FromMe: true, TS: ts.Unix(), Text: text, Read: true}); err != nil {
		return err
	}
	isGroup := strings.HasSuffix(chat, "@"+types.GroupServer)
	return a.st.UpsertChat(chat, isGroup, "", ts.Unix(), 0)
}

// MarkRead clears the unread counter and, unless --no-read, sends blue ticks.
func (a *App) MarkRead(chat string) {
	msgs, err := a.st.UnreadIncoming(chat)
	if err != nil {
		return
	}
	if len(msgs) > 0 && a.cli != nil && !a.noRead && a.cli.IsConnected() {
		type key struct{ chat, sender string }
		groups := map[key][]types.MessageID{}
		for _, m := range msgs {
			k := key{m.RawChat, m.RawSender}
			groups[k] = append(groups[k], m.ID)
		}
		for k, ids := range groups {
			c, err1 := types.ParseJID(k.chat)
			s, err2 := types.ParseJID(k.sender)
			if err1 != nil || err2 != nil {
				continue
			}
			for len(ids) > 0 {
				n := min(len(ids), 50)
				if err := a.cli.MarkRead(a.ctx, ids[:n], time.Now(), c, s); err != nil {
					a.log.Warn().Err(err).Str("chat", chat).Msg("sending read receipt")
				}
				ids = ids[n:]
			}
		}
	}
	_ = a.st.MarkReadLocal(chat)
}

// OpenNumber makes sure a DM with a phone number exists and returns its JID.
func (a *App) OpenNumber(number string) (string, error) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, number)
	if len(digits) < 8 {
		return "", fmt.Errorf("that does not look like a phone number with country code")
	}
	jid := types.NewJID(digits, types.DefaultUserServer)
	if a.cli != nil && a.cli.IsConnected() {
		res, err := a.cli.IsOnWhatsApp(a.ctx, []string{"+" + digits})
		if err == nil && len(res) > 0 {
			if !res[0].IsIn {
				return "", fmt.Errorf("+%s is not on the network", digits)
			}
			jid = res[0].JID
		}
	}
	return jid.String(), a.st.UpsertChat(jid.String(), false, "", time.Now().Unix(), 0)
}
