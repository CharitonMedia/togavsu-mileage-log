// Package mileagelog is the Mileage Log module for Togavsu: people log the trips they
// drive for a matter, and each trip becomes an expense on that matter at the firm's own
// mileage rate.
//
// The module runs in its own container. It reaches core records only through the core
// API with its scoped token and the viewer's context token, so roles, matter walls and
// the firm's expense rules (markup included) come from the core. Expenses are made only
// through the core's createExpense; the module keeps its trips in its own schema
// (mod_mileage_log) through its own database login. It makes no internet calls and uses
// no AI.
package mileagelog

import (
	"database/sql"
	"embed"
	"io"
	"io/fs"
	"log"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// ID is the module id from the manifest.
const ID = "mileage-log"

// Version is the module version from the manifest.
const Version = "1.0.2"

// Prefix is where the core serves the module's pages.
const Prefix = "/m/" + ID

//go:embed package
var packageFS embed.FS

//go:embed pages
var pagesFS embed.FS

// Files returns the package files (manifest, migrations and pending.yaml) by package
// path, read the way the kit reads a package directory.
func Files() (map[string][]byte, error) {
	dir, err := fs.Sub(packageFS, "package")
	if err != nil {
		return nil, err
	}
	return modulekit.Files(dir)
}

// Config is what the container gets: the core's address, its secrets and its own DB.
type Config struct {
	Core  string
	Token string
	DB    *sql.DB
	HTTP  *http.Client
	Now   func() time.Time
	// Log receives the module's log lines. It never gets what a person typed.
	Log *log.Logger
}

// Server is the module's HTTP server.
type Server struct {
	c Config
}

// New returns the server.
func New(c Config) *Server {
	if c.HTTP == nil {
		c.HTTP = http.DefaultClient
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", zero)
	}
	return &Server{c: c}
}

// Handler serves every page and JSON endpoint.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	for _, rt := range s.routes() {
		m.HandleFunc(rt.Method+" "+rt.Path, rt.handler)
	}
	m.HandleFunc("POST /layout/{action}", s.layoutForms())
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	m.HandleFunc("GET /static/{name}", s.static)
	return m
}
