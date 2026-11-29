// MEDIA-TOR Backup copies chosen folders of a Windows computer to a MEDIA-TOR
// server, and downloads files from it. It runs for the signed-in person only and needs no administrator
// rights.
//
//	MediatorBackup.exe              install (asking first), or open the settings
//	  --background                  start without opening the settings page
//	  --portable                    run from where it is, without installing
//	  --yes                         install without asking
//	  --uninstall                   remove it
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"mediator/internal/backupapp"
)

const version = "1.2"

// Delay before the first pass when Windows starts, so as not to slow it.
const startDelay = 45 * time.Second

func main() {
	background := flag.Bool("background", false, "start without opening the settings page")
	portable := flag.Bool("portable", false, "run from where it is, without installing")
	yes := flag.Bool("yes", false, "install without asking")
	uninstall := flag.Bool("uninstall", false, "remove MEDIA-TOR Backup")
	flag.CommandLine.SetOutput(io.Discard)
	flag.Parse()

	system, err := newSystem()
	if err != nil {
		fatal(err)
	}
	switch {
	case *uninstall:
		if !*yes && !ask("Remove MEDIA-TOR Backup from this computer?\n\nYour files here, and the copies on the server, are not touched.") {
			return
		}
		system.stopRunning()
		if err := system.Uninstall(); err != nil {
			fatal(err)
		}
		system.removeProgramLater()
		return
	case !*portable && !system.Installed():
		if !*yes && !ask("Install MEDIA-TOR Backup for your Windows account?\n\n"+
			"It runs near the clock, starts when you sign in, and copies the folders you choose to your MEDIA-TOR server. "+
			"Nothing is copied until you choose them.") {
			return
		}
		if err := system.install(); err != nil {
			fatal(err)
		}
		return
	}

	// One copy runs at a time. Starting another opens the settings of the first.
	release, first, err := system.single()
	if err != nil {
		fatal(err)
	}
	if !first {
		if !*background {
			system.openRunning()
		}
		return
	}
	defer release()

	if err := os.MkdirAll(system.home, 0o700); err != nil {
		fatal(err)
	}
	openLog(filepath.Join(system.home, "app.log"))
	app, err := backupapp.Open(system.home, system)
	if err != nil {
		fatal(err)
	}
	defer app.Close()
	ui, err := app.ServeUI()
	if err != nil {
		fatal(err)
	}
	defer ui.Close()
	// A second start reads this to open the page. Only this account can.
	address := filepath.Join(system.home, "ui.url")
	if err := os.WriteFile(address, []byte(ui.URL), 0o600); err != nil {
		fatal(err)
	}
	defer os.Remove(address)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	delay := time.Duration(0)
	if *background {
		delay = startDelay
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Serve(ctx, delay)
	}()
	if !*background {
		openBrowser(ui.URL)
	}
	log.Print("started")

	// Returns when the person quits.
	err = system.runTray(app, ui.URL)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	if system.removed {
		system.removeProgramLater()
	}
	log.Print("stopped")
	if err != nil {
		fatal(err)
	}
}

// openLog keeps a short record for finding out what went wrong.
func openLog(path string) {
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		_ = os.Rename(path, path+".old")
	}
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
		log.SetOutput(f)
	}
}

func fatal(err error) {
	log.Print(err)
	tell("MEDIA-TOR Backup cannot continue:\n\n" + err.Error())
	os.Exit(1)
}
