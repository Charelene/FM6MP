// Command fm6mp-lsp is the Forza Motorsport 6 LSP server: sign-in, feature gates and cloud saves for FM6 1.0.0.44, built on the shared
// Encore core.
//
//	fm6mp-lsp -listen 127.0.0.1:5090 [-logs DIR] [-schemas online-services-xls-schemas.tsv]
//	          [-pg DSN -schema fm6 -accounts public] [-no-in-game-mods] [-allow-modified-exe]
//
// Without -accounts the server runs in development mode: no account token, no save run, every Logon is taken as it comes. With -accounts
// every request needs an FH2MP account token and, for the game's own requests, the account's current cloud-save run (the FH3MP design).
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"fm6mp/encore/db"
	"fm6mp/encore/lsp"
	"fm6mp/fm6"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:5090", "loopback address to serve on")
	logs := flag.String("logs", "", "folder for requests.log (empty: stdout only)")
	schemas := flag.String("schemas", "", "FM6 descriptor table (online-services-xls-schemas.tsv) for the calls without a built-in schema")
	pg := flag.String("pg", "", "PostgreSQL connection string (empty: ENCORE_PG_DSN; needed for -accounts)")
	schema := flag.String("schema", "fm6", "this server's own schema")
	acctSchema := flag.String("accounts", "", "schema of the Forza Horizon 2 server's account tables; empty = development mode without accounts")
	noMods := flag.Bool("no-in-game-mods", false, "refuse the game's own Mods (card packs) online")
	modified := flag.Bool("allow-modified-exe", false, "accept game clients that do not report the retail 1.0.0.44 exe")
	flag.Parse()

	logger, err := lsp.NewLogger(os.Stdout, *logs)
	if err != nil {
		log.Fatal(err)
	}
	defer logger.Close()
	pol := fm6.DefaultPolicy
	pol.InGameMods = !*noMods
	pol.RetailOnly = !*modified
	srv, skipped, err := fm6.NewServer(logger, fm6.Options{SchemaTable: *schemas, Policy: pol})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range skipped {
		logger.Printf("schema table: skipped %s", s)
	}
	logger.Printf("fm6mp-lsp: %d calls known; in-game mods %v, retail exe only %v", srv.Cat.Len(), pol.InGameMods, pol.RetailOnly)
	if *acctSchema != "" || *pg != "" {
		d, err := db.Open(*pg, *schema)
		if err != nil {
			log.Fatal(err)
		}
		defer d.Close()
		srv.Tx = lsp.DBTx{DB: d}
		if *acctSchema != "" {
			if err := srv.UseAccounts(d, *acctSchema); err != nil {
				log.Fatal(err)
			}
			logger.Printf("accounts: FH2MP sessions in schema %s; cloud saves in schema %s on %s", *acctSchema, *schema, d.Where)
		}
	} else {
		logger.Printf("development mode: no accounts, no cloud saves, transactions kept in memory")
	}
	ln, err := lsp.ListenLoopback(*listen)
	if err != nil {
		log.Fatal(err)
	}
	logger.Printf("serving %s on http://%s (LSP %s%s)", fm6.Title.Name, ln.Addr(), fm6.LSPHost, fm6.LSPPath)
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	if err := hs.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
