package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/consensys/gnark/backend/groth16"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
	"github.com/speakeasy-gno/speakeasy/internal/ceremonytui"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// ceremonyOrigin heads vk.gno files written by seal2.
const ceremonyOrigin = "Keys from the multi-party setup ceremony (docs/ceremony.md); anyone can recompute them from the published transcript."

const ceremonyUsage = `usage: speakeasy ceremony <step> [flags]

steps, in order:
  import-ptau   use a public powers-of-tau file as phase 1 (recommended:
                the Perpetual Powers of Tau .ptau for BN254, 2^18 or more)
  contribute1   or run phase 1 here: add a powers-of-tau contribution
  seal1         verify phase 1 and seal it with a public beacon
  contribute2   add a phase 2 contribution for each circuit
                (-coordinator URL: the guided terminal app; it asks for a name)
  serve         run a coordinator: queue, web contribution page, verification
                of every upload, public transcript (-listen, -web, -slot);
                -closes-at announces the closing time, the minimum number of
                contributions and the drand round that will seal it
  admin         operate a running coordinator: admin status | skip | remove ID | close
                (-coordinator URL; token in SPEAKEASY_CEREMONY_ADMIN)
  seal2         verify phase 2, seal it with the announced drand round
                (checked against drand's key), write keys and vk.gno

Each contributor runs a contribute step on the latest transcript and passes
the directory on. Seal with a beacon nobody could predict at contribution
time, such as a future drand round. The keys are sound if at least one
contributor in each phase discarded their randomness.`

func cmdCeremony(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ceremonyUsage)
		os.Exit(2)
	}
	fs := newFlags("ceremony " + args[0])
	dir := fs.String("dir", "ceremony", "transcript directory")
	beacon := fs.String("beacon", "", "public random beacon value (seal steps)")
	keys := fs.String("keys", "keys/ceremony", "output directory for final keys (seal2)")
	ptau := fs.String("ptau", "", "public .ptau file (import-ptau)")
	coord := fs.String("coordinator", "", "coordinator URL (contribute2 through a coordinator)")
	name := fs.String("name", "", "your name or handle in the public log (with -coordinator)")
	plain := fs.Bool("plain", false, "plain log lines instead of the live screen (contribute2, serve)")
	yes := fs.Bool("yes", false, "join without asking (with -coordinator)")
	listen := fs.String("listen", "127.0.0.1:8090", "listen address (serve)")
	webDir := fs.String("web", "web", "directory with the built web app (serve)")
	closesAt := fs.String("closes-at", "", "when the ceremony stops taking contributions: RFC 3339 time (2026-12-12T18:00:00Z) or a duration from now (72h) (serve)")
	minContrib := fs.Int("min-contributions", 3, "contributions needed before it can be sealed (serve)")
	beaconDelay := fs.Duration("beacon-delay", time.Hour, "the drand round sealing it is due this long after the close (serve)")
	seats := fs.Int("seats-per-ip", 3, "places in line one internet address may hold at once (serve; raise it for a room of people behind one network)")
	installer := fs.String("installer", "", "base URL of the terminal app release, shown as the one-line install on the pages (serve)")
	slot := fs.Duration("slot", 30*time.Minute, "how long each contributor holds their turn (serve; a browser needs ~10 min for Insert)")
	domainSize := fs.Uint64("domain", 0, "DRY RUNS ONLY: phase 1 size (power of two; 0: sized for all circuits)")
	only := fs.String("circuits", "", "DRY RUNS ONLY: comma-separated subset of circuits (serve)")
	gno := fs.String("gno", "realm/r/speakeasy/pool/vk.gno", "output path for the realm's verifying keys (seal2)")
	fs.Parse(args[1:])
	ceremony.Domain = *domainSize
	circuits := ceremony.Circuits
	if *only != "" {
		circuits = strings.Split(*only, ",")
	}

	switch args[0] {
	case "import-ptau":
		if *ptau == "" {
			return errors.New("-ptau is required")
		}
		n, err := ceremony.DomainSize()
		if err != nil {
			return err
		}
		h, err := ceremony.FileHash(*ptau)
		if err != nil {
			return err
		}
		fmt.Printf("%s blake2b-512:\n  %s\ncheck it against the hash the ceremony publishes for this file before trusting it\n", *ptau, h)
		fmt.Printf("importing the first %d powers and checking them (takes a while)…\n", n)
		sum, err := ceremony.ImportPtau(*dir, *ptau, n)
		if err != nil {
			return err
		}
		fmt.Printf("phase 1 imported: srs.bin sha256 %s\npublish the .ptau file's hash with it; next: contribute2\n", sum)
	case "contribute1":
		f, sum, err := ceremony.Contribute1(*dir)
		if err != nil {
			return err
		}
		fmt.Printf("wrote %s\nsha256 %s\npublish this hash; your randomness was never written to disk\n", f, sum)
	case "seal1":
		if *beacon == "" {
			return errors.New("-beacon is required")
		}
		sum, err := ceremony.Seal1(*dir, []byte(*beacon))
		if err != nil {
			return err
		}
		fmt.Printf("phase 1 verified and sealed: srs.bin sha256 %s\n", sum)
	case "serve":
		admin := os.Getenv("SPEAKEASY_CEREMONY_ADMIN")
		c := &ceremony.Coordinator{Dir: *dir, Circuits: circuits, Slot: *slot, Admin: admin, SeatsPerIP: *seats}
		if *installer != "" {
			c.Installer = "curl -fsSL " + strings.TrimRight(*installer, "/") + "/install.sh | sh"
		}
		if *closesAt != "" {
			at, err := time.Parse(time.RFC3339, *closesAt)
			if err != nil {
				d, derr := time.ParseDuration(*closesAt)
				if derr != nil {
					return fmt.Errorf("-closes-at: want an RFC 3339 time or a duration, got %q", *closesAt)
				}
				at = time.Now().Add(d).Truncate(time.Minute)
				// Counted from when the ceremony opens, after preparation.
				c.OpenFor = d
			}
			if c.Plan, err = ceremony.NewPlan(at, *minContrib, *beaconDelay); err != nil {
				return err
			}
		}
		fmt.Println("preparing the starting state of each circuit (first run takes a while)…")
		if err := c.Open(); err != nil {
			return err
		}
		manifest, err := wasmManifest(*webDir)
		if err != nil {
			return err
		}
		if p, _ := ceremony.LoadPlan(*dir); p != nil {
			fmt.Fprintf(os.Stderr, "plan: closes %s, needs %d contributions, sealed with %s round %d (due %s)\npublish %s/plan.json (or its contents) somewhere you do not control before anyone contributes\n",
				p.ClosesAt.Format(time.RFC3339), p.MinContributions, p.Beacon.Network, p.Beacon.Round, p.Beacon.Time.Format(time.RFC3339), *dir)
		} else {
			fmt.Fprintln(os.Stderr, "no plan: no closing time or beacon is announced (fine for dry runs; real ceremonies use -closes-at)")
		}
		web := http.FileServer(http.Dir(*webDir))
		fmt.Fprintf(os.Stderr, "ceremony coordinator on http://%s/ceremony.html (transcript under /transcript/)\n", *listen)
		if admin == "" {
			fmt.Fprintln(os.Stderr, "SPEAKEASY_CEREMONY_ADMIN is unset: the ceremony cannot be closed over HTTP (stop the server instead)")
		}
		mux := http.NewServeMux()
		mux.Handle("GET /speakeasy.wasm.json", manifest)
		mux.Handle("/", c.Handler(web))
		h := securityHeaders("'self'", wasmMIME(mux))
		if *plain {
			return relay.ListenAndServe(*listen, h)
		}
		// The live operator screen, with the server in the background.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		errc := make(chan error, 1)
		go func() { errc <- relay.ListenAndServe(*listen, h) }()
		select {
		case err := <-errc:
			return err
		case <-time.After(300 * time.Millisecond):
		}
		page := "http://" + *listen + "/ceremony.html"
		adminURL := ""
		if admin != "" {
			adminURL = "http://" + *listen + "/admin.html"
		}
		go func() {
			if err := <-errc; err != nil {
				fmt.Fprintln(os.Stderr, err)
				stop()
			}
		}()
		if err := ceremonytui.ServeScreen(ctx, c, page, adminURL, filepath.Join(*dir, "coordinator.log")); err != nil {
			// Not a terminal: plain log lines.
			<-ctx.Done()
		}
		return nil
	case "admin":
		return ceremonyAdmin(*coord, fs.Args())
	case "contribute2":
		if *coord != "" {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return ceremonytui.Run(ctx, ceremonytui.Options{Coordinator: *coord, Name: *name, Plain: *plain, Yes: *yes})
		}
		for _, c := range ceremony.Circuits {
			f, sum, err := ceremony.Contribute2(*dir, c)
			if err != nil {
				return err
			}
			fmt.Printf("wrote %s\nsha256 %s\n", f, sum)
		}
	case "seal2":
		plan, err := ceremony.LoadPlan(*dir)
		if err != nil {
			return err
		}
		seal := []byte(*beacon)
		switch {
		case plan != nil && *beacon != "":
			return errors.New("this ceremony announced its beacon (drand round in plan.json); -beacon is refused")
		case plan != nil:
			r, b, err := ceremony.AnnouncedBeacon(context.Background(), *dir)
			if err != nil {
				return err
			}
			seal = r
			fmt.Printf("beacon: %s round %d, signature verified, randomness %s (saved to beacon.json)\n", b.Network, b.Round, b.Randomness)
		case *beacon == "":
			return errors.New("-beacon is required for a ceremony without plan.json (dry runs only)")
		}
		vks := map[string]groth16.VerifyingKey{}
		for _, c := range ceremony.Circuits {
			k, err := ceremony.Seal2(*dir, c, seal)
			if err != nil {
				return err
			}
			if err := k.Save(*keys, c); err != nil {
				return err
			}
			vks[c] = k.VK
			fmt.Printf("%s: phase 2 verified, keys written to %s (VK digest %s)\n", c, *keys, zk.VKDigest(k.VK))
		}
		if err := os.WriteFile(*gno, []byte(zk.GnoSource("pool", "speakeasy ceremony seal2", ceremonyOrigin, vks, []string{zk.Insert, zk.Withdraw})), 0o644); err != nil {
			return err
		}
		vaultGno := filepath.Join(filepath.Dir(filepath.Dir(*gno)), "vault", "vk.gno")
		if err := os.WriteFile(vaultGno, []byte(zk.GnoSource("vault", "speakeasy ceremony seal2", ceremonyOrigin, vks, []string{zk.Insert, zk.Transact})), 0o644); err != nil {
			return err
		}
		fmt.Printf("wrote %s; regenerate filetests with: speakeasy testvectors -keys %s\n", *gno, *keys)
	default:
		fmt.Fprintln(os.Stderr, ceremonyUsage)
		os.Exit(2)
	}
	return nil
}

// ceremonyAdmin runs one operator command against a coordinator.
func ceremonyAdmin(base string, args []string) error {
	tok := os.Getenv("SPEAKEASY_CEREMONY_ADMIN")
	if base == "" || tok == "" {
		return errors.New("needs -coordinator URL and SPEAKEASY_CEREMONY_ADMIN")
	}
	base = strings.TrimRight(base, "/")
	cmd := "status"
	if len(args) > 0 {
		cmd = args[0]
	}
	call := func(method, path string, body string, out any) error {
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("X-Admin-Token", tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var e struct{ Error string }
			json.NewDecoder(resp.Body).Decode(&e)
			return fmt.Errorf("coordinator said %d: %s", resp.StatusCode, e.Error)
		}
		if out != nil {
			return json.NewDecoder(resp.Body).Decode(out)
		}
		return nil
	}
	switch cmd {
	case "status":
		var v ceremony.AdminView
		if err := call(http.MethodGet, "/api/admin", "", &v); err != nil {
			return err
		}
		fmt.Println(ceremonytui.AdminText(v, base+"/ceremony.html"))
	case "skip":
		if err := call(http.MethodPost, "/api/admin/skip", "{}", nil); err != nil {
			return err
		}
		fmt.Println("the current turn was ended; the next person is up")
	case "remove":
		if len(args) < 2 {
			return errors.New("usage: ceremony admin remove ID (the id from admin status)")
		}
		b, _ := json.Marshal(map[string]string{"id": args[1]})
		if err := call(http.MethodPost, "/api/admin/remove", string(b), nil); err != nil {
			return err
		}
		fmt.Println("removed from the line")
	case "close":
		if err := call(http.MethodPost, "/api/close", "{}", nil); err != nil {
			return err
		}
		fmt.Println("closed: nobody new can join; the current turn may finish")
	default:
		return fmt.Errorf("unknown admin command %q (status, skip, remove ID, close)", cmd)
	}
	return nil
}
