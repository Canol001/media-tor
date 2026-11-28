// Command mediator is a self-hosted platform: a private network between your
// devices and a file drive on top of it. Each device runs the parts it needs.
package main

import (
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"mediator/internal/activity"
	"mediator/internal/auth"
	"mediator/internal/drive"
	"mediator/internal/mdns"
	"mediator/internal/mesh/agent"
	"mediator/internal/mesh/coordinator"
	"mediator/internal/monitor"
	"mediator/internal/phones"
	"mediator/internal/prompt"
	"mediator/internal/server"
)

//go:embed web
var webFiles embed.FS

const usage = `MEDIA-TOR, your devices and files in one place

Files (the web app, on a device that holds files):
  mediator serve       [-data DIR] [-listen :8080] [-https :8444] [-name mediator]
                       [-owner NAME]
                       [-tls-cert FILE -tls-key FILE]
  mediator user add    [-data DIR] NAME
  mediator user passwd [-data DIR] NAME
  mediator user remove [-data DIR] NAME
  mediator user list   [-data DIR]

Network, on each device (as root):
  mediator agent       [-data DIR] [-port 41820] [-advertise IP:PORT] [-verbose]
  mediator join        -server URL -key KEY [-name NAME]
  mediator status | up | down | leave

Hub (on a server every device can reach):
  mediator hub passwd  [-data DIR]
  mediator hub         [-data DIR] [-listen :8443] [-subnet 10.77.0.0/16]
                       [-tls-cert FILE -tls-key FILE] [-relay=false] [-relay-limit MBIT]
`

func main() {
	log.SetFlags(log.LstdFlags)
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func init() {
	// So that Android offers to install the downloaded app.
	_ = mime.AddExtensionType(".apk", "application/vnd.android.package-archive")
	_ = mime.AddExtensionType(".exe", "application/vnd.microsoft.portable-executable")
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	switch command, rest := args[0], args[1:]; command {
	case "serve":
		return serve(rest)
	case "user":
		if len(rest) == 0 {
			return errors.New("say what to do: user add, passwd, remove or list")
		}
		return userCommand(rest[0], rest[1:])
	case "agent":
		return runAgent(rest)
	case "hub":
		if len(rest) > 0 && rest[0] == "passwd" {
			return hubPassword(rest[1:])
		}
		return runHub(rest)
	case "join", "status", "up", "down", "leave":
		return control(command, rest)
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		return fmt.Errorf("unknown command %q; run mediator help", command)
	}
}

func dataDir(dir string) (string, error) {
	return dir, os.MkdirAll(dir, 0o700)
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	data := flags.String("data", "data", "folder for accounts and files")
	listen := flags.String("listen", ":8080", "address to listen on")
	cert := flags.String("tls-cert", "", "TLS certificate file (enables HTTPS)")
	key := flags.String("tls-key", "", "TLS key file")
	secure := flags.String("https", ":8444", "HTTPS address, used by phones (empty: none)")
	socket := flags.String("socket", defaultSocket, "the network agent's control socket")
	name := flags.String("name", "mediator", "answer to NAME.local on the home network (empty: no name)")
	owner := flags.String("owner", "", "account that may manage the network (needed only with several accounts)")
	flags.Parse(args)
	if (*cert == "") != (*key == "") {
		return errors.New("-tls-cert and -tls-key must be used together")
	}

	dir, err := dataDir(*data)
	if err != nil {
		return err
	}
	accounts := auth.New(dir)
	names, err := accounts.List()
	if err != nil {
		return err
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		return err
	}
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		return err
	}

	record, err := activity.Open(filepath.Join(dir, "activity.jsonl"))
	if err != nil {
		return err
	}
	collector, history := monitor.New(), &monitor.History{}

	options := []server.Option{
		server.WithNetwork(*socket, *owner),
		server.WithMonitor(collector, history),
		server.WithActivity(record),
		server.WithSetup(filepath.Join(dir, "setup-code")),
	}
	localName := ""
	if *name != "" {
		localName = *name + ".local"
	}
	// HTTPS with the server's own certificate, beside the plain address.
	var secureListener net.Listener
	var secureConfig *tls.Config
	if *secure != "" {
		certificate, fingerprint, err := coordinator.SelfSigned(filepath.Join(dir, "tls"))
		if err != nil {
			return err
		}
		paired, err := phones.Open(filepath.Join(dir, "phones.json"))
		if err != nil {
			return err
		}
		if secureListener, err = net.Listen("tcp", *secure); err != nil {
			return err
		}
		secureConfig = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		options = append(options, server.WithPhones(paired, fingerprint, secureListener.Addr().(*net.TCPAddr).Port, localName, agent.LocalAddresses))
		log.Printf("HTTPS certificate SHA-256 fingerprint %s", fingerprint)
	}

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler: server.New(accounts, files, web, options...),
		// No overall read or write timeout: large transfers can take hours.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go monitor.Watch(collector, history, 10*time.Second, ctx.Done())
	go func() {
		for {
			if err := files.Cleanup(); err != nil {
				log.Print("clean up: ", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()

	if localName != "" {
		go func() {
			// The server's number still works if this does not. At boot the
			// network may not be ready, so it is tried again.
			reported := false
			for ctx.Err() == nil {
				if err := mdns.Serve(ctx, localName, agent.LocalAddresses); err != nil && !reported {
					log.Print("name on the home network, will keep trying: ", err)
					reported = true
				}
				select {
				case <-ctx.Done():
				case <-time.After(30 * time.Second):
				}
			}
		}()
		log.Printf("also known as %s on the home network", localName)
	}

	scheme := "http"
	if *cert != "" {
		scheme = "https"
	}
	for _, u := range addresses(scheme, listener.Addr().(*net.TCPAddr)) {
		log.Print("open ", u)
	}
	if len(names) == 0 {
		// The installer shows the code; it is not written to the log.
		if _, err := server.SetupCode(filepath.Join(dir, "setup-code")); err != nil {
			return err
		}
		log.Printf("no account yet: open the web page and enter the code in %s", filepath.Join(dir, "setup-code"))
	}

	failed := make(chan error, 2)
	var secureServer *http.Server
	if secureListener != nil {
		secureServer = &http.Server{
			Handler: srv.Handler, TLSConfig: secureConfig,
			ReadHeaderTimeout: srv.ReadHeaderTimeout, IdleTimeout: srv.IdleTimeout, MaxHeaderBytes: srv.MaxHeaderBytes,
			// Browsers refusing the unfamiliar certificate would fill the log.
			ErrorLog: log.New(io.Discard, "", 0),
		}
		for _, u := range addresses("https", secureListener.Addr().(*net.TCPAddr)) {
			log.Print("open ", u)
		}
		go func() { failed <- secureServer.ServeTLS(secureListener, "", "") }()
	}
	go func() {
		if *cert != "" {
			failed <- srv.ServeTLS(listener, *cert, *key)
		} else {
			failed <- srv.Serve(listener)
		}
	}()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	log.Print("stopping")
	grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if secureServer != nil {
		if err := secureServer.Shutdown(grace); err != nil {
			secureServer.Close()
		}
	}
	if err := srv.Shutdown(grace); err != nil {
		return srv.Close()
	}
	return nil
}

// addresses lists the URLs other devices on the network can try.
func addresses(scheme string, a *net.TCPAddr) []string {
	url := func(host string) string {
		return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, fmt.Sprint(a.Port)))
	}
	if !a.IP.IsUnspecified() {
		return []string{url(a.IP.String())}
	}
	out := []string{url("localhost")}
	all, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, item := range all {
		if n, ok := item.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			out = append(out, url(n.IP.String()))
		}
	}
	return out
}

func userCommand(action string, args []string) error {
	flags := flag.NewFlagSet("user "+action, flag.ExitOnError)
	data := flags.String("data", "data", "folder for accounts and files")
	flags.Parse(args)

	dir, err := dataDir(*data)
	if err != nil {
		return err
	}
	accounts := auth.New(dir)

	if action == "list" {
		names, err := accounts.List()
		for _, name := range names {
			fmt.Println(name)
		}
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("give exactly one username, after any flags")
	}
	name := flags.Arg(0)

	switch action {
	case "add", "passwd":
		password, err := prompt.NewPassword()
		if err != nil {
			return err
		}
		if err := accounts.SetPassword(name, password, action == "add"); err != nil {
			return err
		}
	case "remove":
		if err := accounts.Remove(name); err != nil {
			return err
		}
		fmt.Println("The account is removed. Its files are still on disk.")
	default:
		return fmt.Errorf("unknown user command %q", action)
	}
	fmt.Println("done")
	return nil
}
