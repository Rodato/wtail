package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// screenText dumps a simulation screen as plain text, one line per row.
func screenText(s tcell.SimulationScreen) string {
	cells, w, h := s.GetContents()
	var b strings.Builder
	for y := range h {
		var line strings.Builder
		for x := range w {
			c := cells[y*w+x]
			if len(c.Runes) == 0 {
				line.WriteRune(' ')
				continue
			}
			line.WriteString(string(c.Runes))
		}
		b.WriteString(strings.TrimRight(line.String(), " ") + "\n")
	}
	return b.String()
}

// drive runs the UI on a fake 120x34 screen, feeds keys, and returns what is drawn.
func drive(t *testing.T, anonMode bool, keys ...tcell.Key) string {
	t.Helper()
	a, err := newDemoApp(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.status.Store("online")
	u := NewUI(a, anonMode)
	a.ui.Store(u)

	scr := tcell.NewSimulationScreen("UTF-8")
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	scr.SetSize(100, 30)
	u.app.SetScreen(scr)

	done := make(chan error, 1)
	go func() { done <- u.Run() }()
	time.Sleep(300 * time.Millisecond)
	for _, k := range keys {
		scr.InjectKey(k, 0, tcell.ModNone)
		time.Sleep(150 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	got := make(chan string, 1)
	u.boss.Stop()
	u.app.QueueUpdate(func() { got <- screenText(scr) }) // read inside the event loop: no race with drawing
	out := <-got
	u.app.Stop()
	<-done
	if dump := os.Getenv("WTAIL_DUMP"); dump != "" {
		t.Logf("\n%s", out)
	}
	return out
}

func TestLayoutAndOpenChat(t *testing.T) {
	out := drive(t, false, tcell.KeyEnter)
	for _, want := range []string{"wtail v" + version, "online", "Status", "Chats", "Groups", "Richard", "Fútbol jueves"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen is missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(out), "whatsapp") {
		t.Error("the word whatsapp must never be on screen")
	}
	if !strings.Contains(out, "] Me: ") && !strings.Contains(out, "] Richard: ") {
		t.Errorf("opening the first chat should show log lines:\n%s", out)
	}
}

func TestAnonHidesNames(t *testing.T) {
	out := drive(t, true, tcell.KeyEnter)
	for _, name := range []string{"Richard", "Mamá", "Familia"} {
		if strings.Contains(out, name) {
			t.Errorf("anon mode shows %q", name)
		}
	}
	if !strings.Contains(out, anon("573001112233@s.whatsapp.net")) {
		t.Error("anon mode should show the hex id of the first chat")
	}
}

func TestBossScreen(t *testing.T) {
	out := drive(t, false, tcell.KeyCtrlB)
	if strings.Contains(out, "Chats") || strings.Contains(out, "Richard") {
		t.Error("boss screen still shows the chat UI")
	}
	if !strings.Contains(out, "INFO") {
		t.Errorf("boss screen should look like a log:\n%s", out)
	}
}

func TestSendInDemo(t *testing.T) {
	a, err := newDemoApp(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	chat := demoPeople[0].jid
	if err := a.Send(chat, "probando 123"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := a.st.Messages(chat, 5)
	if last := msgs[len(msgs)-1]; last.Text != "probando 123" || !last.FromMe {
		t.Fatalf("last message = %+v", last)
	}
}

func TestExtractText(t *testing.T) {
	if _, ok := extractText(nil); ok {
		t.Error("nil message should be skipped")
	}
}
