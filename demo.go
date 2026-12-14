package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"
)

// runDemo opens the UI over a throwaway store filled with invented chats.
func runDemo(ctx context.Context, anonMode bool) error {
	dir, err := os.MkdirTemp("", "wtail-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	a, err := newDemoApp(ctx, dir)
	if err != nil {
		return err
	}
	defer a.st.Close()
	a.status.Store("online")
	u := NewUI(a, anonMode)
	a.ui.Store(u)
	go demoTraffic(ctx, a)
	return u.Run()
}

func newDemoApp(ctx context.Context, dir string) (*App, error) {
	st, err := OpenStore(filepath.Join(dir, "demo.db"))
	if err != nil {
		return nil, err
	}
	a := NewApp(ctx, nil, st, zerolog.Nop())
	seedDemo(a)
	return a, nil
}

type demoPerson struct{ jid, name string }

var (
	demoPeople = []demoPerson{
		{"573001112233@s.whatsapp.net", "Richard"},
		{"573004445566@s.whatsapp.net", "Mamá"},
		{"573007778899@s.whatsapp.net", "Caro"},
		{"5215512345678@s.whatsapp.net", "Jamie"},
		{"34612345678@s.whatsapp.net", "Víctor"},
		{"573150001122@s.whatsapp.net", "Pipe"},
	}
	demoGroups = []demoPerson{
		{"120363000000000001@g.us", "Fútbol jueves ⚽"},
		{"120363000000000002@g.us", "Familia"},
		{"120363000000000003@g.us", "Plural · equipo"},
		{"120363000000000004@g.us", "Asado del sábado"},
	}
	demoLines = []string{
		"jajaja", "¿Vas a ir hoy?", "Dale, nos vemos a las 7", "Mandame la ubicación",
		"No puedo, estoy en reunión", "Ya salí", "¿Viste lo que pasó?", "Qué locura",
		"Listo, quedó", "Uf, buenísimo", "Te llamo en un rato", "Mañana sí o sí",
		"¿Alguien tiene el link?", "Voy tarde 15 min", "Gracias!!", "😂😂😂",
	}
)

func seedDemo(a *App) {
	now := time.Now()
	me := a.OwnJID()
	_ = a.st.Tx(func(q execer) error {
		for i, p := range demoPeople {
			base := now.Add(-time.Duration(i*i*7+1) * time.Hour)
			_ = upsertChat(q, p.jid, false, p.name, base.Unix(), 0)
			for k := range 14 {
				ts := base.Add(-time.Duration(14-k) * 9 * time.Minute)
				fromMe := rand.IntN(3) == 0
				sender, push := p.jid, p.name
				if fromMe {
					sender, push = me, ""
				}
				_, _ = insertMsg(q, Msg{Chat: p.jid, ID: fmt.Sprintf("d%d-%d", i, k), Sender: sender,
					RawChat: p.jid, RawSender: sender, PushName: push, FromMe: fromMe,
					TS: ts.Unix(), Text: demoLines[rand.IntN(len(demoLines))], Read: true})
			}
		}
		for i, g := range demoGroups {
			base := now.Add(-time.Duration(i*13+2) * time.Hour)
			_ = upsertChat(q, g.jid, true, g.name, base.Unix(), 0)
			for k := range 18 {
				ts := base.Add(-time.Duration(18-k) * 4 * time.Minute)
				p := demoPeople[rand.IntN(len(demoPeople))]
				_, _ = insertMsg(q, Msg{Chat: g.jid, ID: fmt.Sprintf("g%d-%d", i, k), Sender: p.jid,
					RawChat: g.jid, RawSender: p.jid, PushName: p.name,
					TS: ts.Unix(), Text: demoLines[rand.IntN(len(demoLines))], Read: true})
			}
		}
		_, _ = q.Exec(`UPDATE chats SET unread = 2 WHERE jid = ?`, demoGroups[0].jid)
		_, _ = q.Exec(`UPDATE chats SET unread = 1 WHERE jid = ?`, demoPeople[2].jid)
		return nil
	})
}

// demoTraffic drops a new incoming message every few seconds.
func demoTraffic(ctx context.Context, a *App) {
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(6+rand.IntN(10)) * time.Second):
		}
		n++
		var chat, sender, push string
		isGroup := rand.IntN(2) == 0
		p := demoPeople[rand.IntN(len(demoPeople))]
		sender, push = p.jid, p.name
		if isGroup {
			chat = demoGroups[rand.IntN(len(demoGroups))].jid
		} else {
			chat = p.jid
		}
		ts := time.Now().Unix()
		_, _ = a.st.InsertMsg(Msg{Chat: chat, ID: fmt.Sprintf("live-%d", n), Sender: sender, RawChat: chat,
			RawSender: sender, PushName: push, TS: ts, Text: demoLines[rand.IntN(len(demoLines))]})
		unread := 1
		if u := a.ui.Load(); u != nil && u.isOpen(chat) {
			unread = 0
		}
		_ = a.st.UpsertChat(chat, isGroup, "", ts, unread)
		a.refresh(chat)
	}
}
