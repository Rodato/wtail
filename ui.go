package main

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const version = "1.6.6"

var (
	colText    = tcell.NewHexColor(0xbcbcbc)
	colDim     = tcell.NewHexColor(0x6c6c6c)
	colBorder  = tcell.NewHexColor(0x4e4e4e)
	colTitle   = tcell.NewHexColor(0x9e9e9e)
	colUnread  = tcell.NewHexColor(0xffffff)
	colSelBg   = tcell.NewHexColor(0x3a3a3a)
	tagDim     = "[#6c6c6c]"
	tagMe      = "[#87af87]"
	tagOther   = "[#d7af87]"
	tagWarn    = "[#d78787]"
	tagReset   = "[-]"
	termTitle  = "tail -f /var/log/worker/app.log"
	listWidth  = 34
	historyMax = 400
)

// UI is the terminal interface. Every field below app is only touched from the
// tview event loop, except current (atomic, read by the WhatsApp goroutines).
type UI struct {
	a   *App
	app *tview.Application

	pages  *tview.Pages
	header *tview.TextView
	status *tview.TextView
	chats  *tview.Table
	groups *tview.Table
	msgs   *tview.TextView
	input  *tview.InputField
	footer *tview.TextView
	boss   *Boss

	current   atomic.Value // string: JID of the open chat
	chatRows  []Chat
	groupRows []Chat
	filter    string
	incognito bool
	bossOn    atomic.Bool // read by WhatsApp goroutines via isOpen
	notice    string

	refreshMu      sync.Mutex
	refreshPending bool
	refreshChats   map[string]bool
}

func NewUI(a *App, incognito bool) *UI {
	u := &UI{a: a, app: tview.NewApplication(), incognito: incognito, refreshChats: map[string]bool{}}
	u.current.Store("")

	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault
	tview.Styles.ContrastBackgroundColor = tcell.ColorDefault
	tview.Styles.PrimaryTextColor = colText
	tview.Styles.BorderColor = colBorder
	tview.Styles.TitleColor = colTitle

	u.header = tview.NewTextView().SetDynamicColors(true)
	u.footer = tview.NewTextView().SetDynamicColors(true)
	u.footer.SetText(tagDim + " tab focus · enter open/send · ^b tail · ^n anon · /help · ^c quit" + tagReset)

	u.status = tview.NewTextView().SetDynamicColors(true)
	u.status.SetBorder(true).SetTitle(" Status ")

	u.chats = u.newList(" Chats ")
	u.groups = u.newList(" Groups ")

	u.msgs = tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(true).SetWordWrap(true)
	u.msgs.SetBorder(true)

	u.input = tview.NewInputField().SetLabel("> ").
		SetLabelColor(colDim).
		SetFieldBackgroundColor(tcell.ColorDefault).
		SetFieldTextColor(colText)
	u.input.SetBorder(true)
	u.input.SetDoneFunc(u.onInputDone)
	u.input.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		switch ev.Key() {
		case tcell.KeyPgUp, tcell.KeyPgDn:
			u.scrollMsgs(ev.Key())
			return nil
		}
		return ev
	})

	left := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(u.status, 4, 0, false).
		AddItem(u.chats, 0, 3, true).
		AddItem(u.groups, 0, 2, false)
	right := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(u.msgs, 0, 1, false).
		AddItem(u.input, 3, 0, false)
	body := tview.NewFlex().
		AddItem(left, listWidth, 0, true).
		AddItem(right, 0, 1, false)
	main := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(u.header, 1, 0, false).
		AddItem(body, 0, 1, true).
		AddItem(u.footer, 1, 0, false)

	u.boss = NewBoss(u.app)
	u.pages = tview.NewPages().
		AddPage("main", main, true, true).
		AddPage("boss", u.boss.view, true, false)

	u.app.SetRoot(u.pages, true).EnableMouse(true).SetFocus(u.chats)
	u.app.SetInputCapture(u.globalKeys)
	return u
}

func (u *UI) newList(title string) *tview.Table {
	t := tview.NewTable().SetSelectable(true, false)
	t.SetSelectedStyle(tcell.StyleDefault.Background(colSelBg).Foreground(colUnread))
	t.SetBorder(true).SetTitle(title)
	t.SetSelectedFunc(func(row, _ int) {
		rows := u.chatRows
		if t == u.groups {
			rows = u.groupRows
		}
		if row >= 0 && row < len(rows) {
			u.open(rows[row].JID)
			u.app.SetFocus(u.input)
		}
	})
	return t
}

// Run blocks until the user quits.
func (u *UI) Run() error {
	fmt.Print("\033]0;" + termTitle + "\007")
	u.reloadLists()
	u.renderHeader()
	return u.app.Run()
}

func (u *UI) isOpen(chat string) bool {
	return !u.bossOn.Load() && u.current.Load().(string) == chat
}

// ---------------------------------------------------------------- keys

func (u *UI) globalKeys(ev *tcell.EventKey) *tcell.EventKey {
	switch ev.Key() {
	case tcell.KeyCtrlB, tcell.KeyF12:
		u.toggleBoss()
		return nil
	case tcell.KeyCtrlC:
		u.app.Stop()
		return nil
	}
	if u.bossOn.Load() {
		return nil // the fake log ignores everything else
	}
	switch ev.Key() {
	case tcell.KeyCtrlN:
		u.incognito = !u.incognito
		u.reloadLists()
		u.renderMessages()
		u.renderHeader()
		return nil
	case tcell.KeyTab:
		u.cycleFocus(1)
		return nil
	case tcell.KeyBacktab:
		u.cycleFocus(-1)
		return nil
	}
	return ev
}

func (u *UI) cycleFocus(dir int) {
	order := []tview.Primitive{u.chats, u.groups, u.msgs, u.input}
	cur := u.app.GetFocus()
	i := 0
	for k, p := range order {
		if p == cur {
			i = k
		}
	}
	u.app.SetFocus(order[(i+dir+len(order))%len(order)])
}

func (u *UI) scrollMsgs(k tcell.Key) {
	row, _ := u.msgs.GetScrollOffset()
	_, _, _, h := u.msgs.GetInnerRect()
	step := max(h-2, 1)
	if k == tcell.KeyPgUp {
		row = max(row-step, 0)
	} else {
		row += step
	}
	u.msgs.ScrollTo(row, 0)
}

func (u *UI) toggleBoss() {
	on := !u.bossOn.Load()
	u.bossOn.Store(on)
	if on {
		u.pages.SwitchToPage("boss")
		u.boss.Start()
		return
	}
	u.boss.Stop()
	u.pages.SwitchToPage("main")
	u.app.SetFocus(u.chats)
	u.reloadLists()
	if c := u.current.Load().(string); c != "" {
		u.open(c)
	}
}

// ---------------------------------------------------------------- input

func (u *UI) onInputDone(key tcell.Key) {
	switch key {
	case tcell.KeyEscape:
		u.app.SetFocus(u.chats)
		return
	case tcell.KeyEnter:
	default:
		return
	}
	text := strings.TrimSpace(u.input.GetText())
	if text == "" {
		return
	}
	u.input.SetText("")
	if strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "//") {
		u.command(text)
		return
	}
	text = strings.TrimPrefix(text, "/") // "//foo" sends "/foo"
	chat := u.current.Load().(string)
	if chat == "" {
		u.flash("open a chat first (enter on the list, or /open +57300...)")
		return
	}
	go func() {
		err := u.a.Send(chat, text)
		u.app.QueueUpdateDraw(func() {
			if err != nil {
				u.flash("send failed: " + err.Error())
				u.input.SetText(text)
				return
			}
			u.reloadLists()
			u.renderMessages()
		})
	}()
}

func (u *UI) command(line string) {
	cmd, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	switch cmd {
	case "/q", "/quit", "/exit":
		u.app.Stop()
	case "/f", "/find":
		u.filter = strings.ToLower(arg)
		u.reloadLists()
	case "/open", "/o":
		go func() {
			jid, err := u.a.OpenNumber(arg)
			u.app.QueueUpdateDraw(func() {
				if err != nil {
					u.flash(err.Error())
					return
				}
				u.reloadLists()
				u.open(jid)
			})
		}()
	case "/anon":
		u.incognito = !u.incognito
		u.reloadLists()
		u.renderMessages()
	case "/help", "/h":
		u.showHelp()
	default:
		u.flash("unknown command " + cmd + " — /help")
	}
}

func (u *UI) showHelp() {
	u.current.Store("")
	u.msgs.SetTitle(" help ")
	u.msgs.SetText(strings.Join([]string{
		tagDim + "keys" + tagReset,
		"  tab / shift-tab   move between Chats, Groups, log and input",
		"  enter             open the selected chat / send the line",
		"  esc               back to the chat list",
		"  pgup / pgdn       scroll the log while typing",
		"  ctrl-b  or  f12   swap to a fake tail -f (and back)",
		"  ctrl-n            anonymize every name as a hex id",
		"  ctrl-c            quit",
		"",
		tagDim + "commands" + tagReset,
		"  /open +573001234567   start a chat with a number",
		"  /find text            filter both lists (/find alone clears)",
		"  /anon                 same as ctrl-n",
		"  //text                send a line that starts with /",
		"  /quit",
	}, "\n"))
	u.msgs.ScrollToBeginning()
}

func (u *UI) flash(s string) {
	u.notice = s
	u.renderHeader()
	go func() {
		time.Sleep(4 * time.Second)
		u.app.QueueUpdateDraw(func() {
			if u.notice == s {
				u.notice = ""
				u.renderHeader()
			}
		})
	}()
}

// ---------------------------------------------------------------- rendering

// requestRefresh is safe from any goroutine; bursts collapse into one redraw.
func (u *UI) requestRefresh(chat string) {
	u.refreshMu.Lock()
	if chat != "" {
		u.refreshChats[chat] = true
	}
	if u.refreshPending {
		u.refreshMu.Unlock()
		return
	}
	u.refreshPending = true
	u.refreshMu.Unlock()

	time.AfterFunc(150*time.Millisecond, func() {
		u.refreshMu.Lock()
		chats := u.refreshChats
		u.refreshChats = map[string]bool{}
		u.refreshPending = false
		u.refreshMu.Unlock()

		u.app.QueueUpdateDraw(func() {
			if u.bossOn.Load() {
				return
			}
			u.reloadLists()
			u.renderHeader()
			if cur := u.current.Load().(string); cur != "" && chats[cur] {
				u.renderMessages()
				go u.a.MarkRead(cur)
			}
		})
	})
}

func (u *UI) renderHeader() {
	state := u.a.Status()
	dot := tagMe + "online" + tagReset
	if state != "online" {
		dot = tagWarn + state + tagReset
	}
	line := fmt.Sprintf(" wtail v%s  %s", version, dot)
	if u.incognito {
		line += tagDim + "  anon" + tagReset
	}
	if u.filter != "" {
		line += tagDim + "  filter:" + tview.Escape(u.filter) + tagReset
	}
	if u.notice != "" {
		line += "   " + tagWarn + tview.Escape(u.notice) + tagReset
	}
	u.header.SetText(line)

	unread := 0
	for _, c := range append(append([]Chat{}, u.chatRows...), u.groupRows...) {
		unread += c.Unread
	}
	me := u.a.OwnJID()
	who := "+" + strings.SplitN(me, "@", 2)[0]
	if u.incognito || u.a.cli == nil {
		who = anon(me)
	}
	u.status.SetText(fmt.Sprintf(" %s\n %s%d chats · %d groups · %d new%s",
		who, tagDim, len(u.chatRows), len(u.groupRows), unread, tagReset))
}

func (u *UI) reloadLists() {
	all, err := u.a.st.Chats()
	if err != nil {
		u.flash("db: " + err.Error())
		return
	}
	u.chatRows, u.groupRows = u.chatRows[:0], u.groupRows[:0]
	for _, c := range all {
		if u.filter != "" && !strings.Contains(strings.ToLower(u.a.ChatName(c)), u.filter) &&
			!strings.Contains(c.JID, u.filter) {
			continue
		}
		if c.IsGroup {
			u.groupRows = append(u.groupRows, c)
		} else {
			u.chatRows = append(u.chatRows, c)
		}
	}
	u.fillTable(u.chats, u.chatRows)
	u.fillTable(u.groups, u.groupRows)
	u.renderHeader()
}

func (u *UI) fillTable(t *tview.Table, rows []Chat) {
	selected := ""
	if r, _ := t.GetSelection(); r >= 0 && r < t.GetRowCount() {
		if ref, ok := t.GetCell(r, 0).GetReference().(string); ok {
			selected = ref
		}
	}
	t.Clear()
	sel := 0
	for i, c := range rows {
		name := u.displayChat(c)
		cell := tview.NewTableCell(tview.Escape(name)).SetExpansion(1).SetMaxWidth(listWidth - 12).SetReference(c.JID)
		when := tview.NewTableCell(relTime(c.LastTS)).SetAlign(tview.AlignRight).SetTextColor(colDim)
		if c.Unread > 0 {
			cell.SetTextColor(colUnread).SetAttributes(tcell.AttrBold)
			when = tview.NewTableCell(fmt.Sprintf("%d new", c.Unread)).SetAlign(tview.AlignRight).
				SetTextColor(colUnread).SetAttributes(tcell.AttrBold)
		}
		if c.JID == u.current.Load().(string) {
			cell.SetText("› " + tview.Escape(name))
		}
		t.SetCell(i, 0, cell)
		t.SetCell(i, 1, when)
		if c.JID == selected {
			sel = i
		}
	}
	if len(rows) > 0 {
		t.Select(sel, 0)
	}
}

func (u *UI) displayChat(c Chat) string {
	if u.incognito {
		return anon(c.JID)
	}
	return u.a.ChatName(c)
}

func (u *UI) open(jid string) {
	u.current.Store(jid)
	u.renderMessages()
	u.reloadLists()
	go func() {
		u.a.MarkRead(jid)
		u.app.QueueUpdateDraw(u.reloadLists)
	}()
}

func (u *UI) renderMessages() {
	jid := u.current.Load().(string)
	if jid == "" {
		return
	}
	c, ok := u.a.st.Chat(jid)
	if !ok {
		c = Chat{JID: jid}
	}
	u.msgs.SetTitle(" " + tview.Escape(u.displayChat(c)) + " ")

	msgs, err := u.a.st.Messages(jid, historyMax)
	if err != nil {
		u.msgs.SetText(tagWarn + err.Error() + tagReset)
		return
	}
	var b strings.Builder
	if len(msgs) == 0 {
		b.WriteString(tagDim + "no messages yet — type below and press enter" + tagReset)
	}
	for _, m := range msgs {
		ts := time.Unix(m.TS, 0).Format("06-01-02 15:04:05")
		who := tagOther + tview.Escape(u.senderName(m)) + tagReset
		if m.FromMe {
			who = tagMe + "Me" + tagReset
		}
		text := tview.Escape(m.Text)
		text = strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", 22))
		fmt.Fprintf(&b, "%s[%s]%s %s: %s\n", tagDim, ts, tagReset, who, text)
	}
	u.msgs.SetText(strings.TrimRight(b.String(), "\n"))
	if u.app.GetFocus() != u.msgs {
		u.msgs.ScrollToEnd()
	}
}

func (u *UI) senderName(m Msg) string {
	if u.incognito {
		return anon(m.Sender)
	}
	return u.a.Name(m.Sender, m.PushName)
}

func relTime(ts int64) string {
	if ts == 0 {
		return ""
	}
	t, now := time.Unix(ts, 0), time.Now()
	day := func(x time.Time) time.Time { y, m, d := x.Date(); return time.Date(y, m, d, 0, 0, 0, 0, x.Location()) }
	days := int(day(now).Sub(day(t)).Hours() / 24)
	switch {
	case days <= 0:
		return t.Format("15:04")
	case days == 1:
		return "Yesterday"
	case days < 7:
		return t.Format("Mon")
	case t.Year() == now.Year():
		return t.Format("Jan 02")
	default:
		return t.Format("02/01/06")
	}
}
