package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func main() {
	home, _ := os.UserHomeDir()
	dataDir := flag.String("data", filepath.Join(home, ".local", "share", "wtail"), "where the session and messages are kept")
	phone := flag.String("phone", "", "pair with a code instead of a QR (your number with country code, e.g. 573001234567)")
	anonFlag := flag.Bool("anon", false, "start with every name shown as a hex id")
	noRead := flag.Bool("no-read", false, "never send read receipts (blue ticks)")
	logout := flag.Bool("logout", false, "unlink this device and delete the local session")
	demo := flag.Bool("demo", false, "run with made-up chats, without connecting")
	debug := flag.Bool("debug", false, "verbose log in <data>/wtail.log")
	showVersion := flag.Bool("version", false, "print version")
	flag.Parse()

	if *showVersion {
		fmt.Println("wtail", version)
		return
	}
	if err := run(*dataDir, *phone, *anonFlag, *noRead, *logout, *demo, *debug); err != nil {
		fmt.Fprintln(os.Stderr, "wtail:", err)
		os.Exit(1)
	}
}

func run(dataDir, phone string, anonMode, noRead, logout, demo, debug bool) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if demo {
		return runDemo(ctx, anonMode)
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(dataDir, "wtail.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	level := zerolog.InfoLevel
	if debug {
		level = zerolog.DebugLevel
	}
	zl := zerolog.New(logFile).With().Timestamp().Logger().Level(level)
	waLogger := waLog.Zerolog(zl)

	sessionPath := filepath.Join(dataDir, "session.db")
	container, err := sqlstore.New(ctx, "sqlite3",
		"file:"+sessionPath+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000", waLogger.Sub("db"))
	if err != nil {
		return fmt.Errorf("opening session: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("loading device: %w", err)
	}
	store.SetOSInfo("wtail", [3]uint32{1, 6, 6})

	cli := whatsmeow.NewClient(device, waLogger.Sub("client"))
	st, err := OpenStore(filepath.Join(dataDir, "wtail.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	if logout {
		return doLogout(ctx, cli, dataDir)
	}

	a := NewApp(ctx, cli, st, zl)
	a.noRead = noRead
	cli.AddEventHandler(a.handle) // before connecting, so the first history sync is kept

	if cli.Store.ID == nil {
		if err := pair(ctx, cli, phone); err != nil {
			return err
		}
	} else if err := cli.Connect(); err != nil {
		return fmt.Errorf("connecting: %w", err)
	}
	defer cli.Disconnect()

	u := NewUI(a, anonMode)
	a.ui.Store(u)
	return u.Run()
}

// pair links this program as a new device, by QR or by phone code.
func pair(ctx context.Context, cli *whatsmeow.Client, phone string) error {
	qrChan, err := cli.GetQRChannel(ctx)
	if err != nil {
		return err
	}
	if err := cli.Connect(); err != nil {
		return fmt.Errorf("connecting: %w", err)
	}
	asked := false
	for item := range qrChan {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if phone != "" {
				if asked {
					continue
				}
				asked = true
				code, err := cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Mac OS)")
				if err != nil {
					return fmt.Errorf("asking for a pairing code: %w", err)
				}
				fmt.Printf("\nOn your phone: Linked devices → Link a device → Link with phone number instead\nCode: %s\n\n", code)
				continue
			}
			fmt.Print("\033[H\033[2J")
			fmt.Println("Phone → Settings → Linked devices → Link a device, and scan:")
			fmt.Println()
			qrterminal.GenerateHalfBlock(item.Code, qrterminal.L, os.Stdout)
			fmt.Printf("\n(code refreshes in %s · ctrl-c to cancel)\n", item.Timeout.Round(time.Second))
		case whatsmeow.QRChannelSuccess.Event:
			fmt.Println("Linked. Pulling recent history…")
			time.Sleep(2 * time.Second)
			return nil
		case whatsmeow.QRChannelTimeout.Event:
			return errors.New("pairing timed out, run it again")
		default:
			if item.Error != nil {
				return fmt.Errorf("pairing: %w", item.Error)
			}
			if strings.HasPrefix(item.Event, "err") {
				return fmt.Errorf("pairing failed: %s", item.Event)
			}
		}
	}
	return errors.New("pairing cancelled")
}

func doLogout(ctx context.Context, cli *whatsmeow.Client, dataDir string) error {
	if cli.Store.ID != nil {
		if err := cli.Connect(); err == nil {
			if err := cli.Logout(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "could not unlink remotely (remove it from the phone):", err)
			}
		}
	}
	for _, f := range []string{"session.db", "session.db-wal", "session.db-shm", "wtail.db", "wtail.db-wal", "wtail.db-shm"} {
		_ = os.Remove(filepath.Join(dataDir, f))
	}
	fmt.Println("Unlinked; local session and messages removed.")
	return nil
}
