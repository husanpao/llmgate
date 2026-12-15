// Package routeadmin implements the route table management API (lg_routes):
// create / update / delete with alias maintenance, reference checks and the
// nested-route graph check, all inside one transaction.
package routeadmin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// InUseError reports the routes that still reference a route being deleted.
type InUseError struct{ Routes []string }

func (e *InUseError) Error() string { return "in use by: " + strings.Join(e.Routes, ", ") }

// Service manages the route table.
type Service struct {
	db       *sqlite.DB
	now      func() int64
	onChange func()
}

// SetOnChange registers a hook run after every successful write (the gateway
// uses it to drop its route snapshot).
func (s *Service) SetOnChange(fn func()) { s.onChange = fn }

func (s *Service) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

// New builds the service.
func New(db *sqlite.DB) *Service {
	return &Service{db: db, now: func() int64 { return time.Now().UnixMilli() }}
}

// List returns every route ordered by name.
func (s *Service) List() ([]route.Route, error) {
	rows, err := s.db.RouteRows()
	if err != nil {
		return nil, err
	}
	owners, err := s.db.RouteAliasOwners()
	if err != nil {
		return nil, err
	}
	out := make([]route.Route, 0, len(rows))
	for _, row := range rows {
		r, err := decode(row, owners[row.Name])
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Get loads one route by name. Aliases are not resolved: the reference looks up
// /api/routes/{name} by the route key only.
func (s *Service) Get(name string) (route.Route, error) {
	row, err := s.db.RouteRow(name)
	if err != nil {
		return route.Route{}, err
	}
	aliases, err := s.db.RouteAliases(name)
	if err != nil {
		return route.Route{}, err
	}
	return decode(row, aliases)
}

// Create adds a route. The body carries the name; every other field is
// validated by route.Build.
func (s *Service) Create(in map[string]any) (route.Route, error) {
	name, ok := in["name"].(string)
	if !ok {
		return route.Route{}, &route.Error{Msg: "Missing field: name"}
	}
	if !route.ValidName(name) {
		return route.Route{}, &route.Error{Msg: "Invalid field: name"}
	}
	err := s.db.WithTx(func(tx *sql.Tx) error {
		exists, err := sqlite.NewTxQuery(tx).RouteExists(name)
		if err != nil {
			return err
		}
		if exists {
			return sqlite.ErrExists
		}
		owner, found, err := sqlite.NewTxQuery(tx).AliasOwner(name)
		if err != nil {
			return err
		}
		if found && owner != "" {
			return sqlite.ErrExists
		}
		built, aliases, err := route.Build(in, name, sqlite.NewTxQuery(tx), route.Options{CheckRefs: true})
		if err != nil {
			return err
		}
		now := s.now()
		built.CreatedAt = now
		built.UpdatedAt = now
		return write(tx, built, aliases)
	})
	if err != nil {
		return route.Route{}, err
	}
	s.changed()
	return s.Get(name)
}

// Update partially updates a route; the name itself cannot change.
func (s *Service) Update(name string, in map[string]any) (route.Route, error) {
	old, err := s.Get(name)
	if err != nil {
		return route.Route{}, err
	}
	delete(in, "name")
	err = s.db.WithTx(func(tx *sql.Tx) error {
		built, aliases, err := route.Build(in, name, sqlite.NewTxQuery(tx),
			route.Options{CheckRefs: true, Existing: &old})
		if err != nil {
			return err
		}
		built.CreatedAt = old.CreatedAt
		built.UpdatedAt = s.now()
		return write(tx, built, aliases)
	})
	if err != nil {
		return route.Route{}, err
	}
	s.changed()
	return s.Get(name)
}

// Delete removes a route and its aliases. A route still referenced by another
// route (fallback, nested target or classifier / decision_route) is refused.
func (s *Service) Delete(name string) error {
	routes, err := s.List()
	if err != nil {
		return err
	}
	var users []string
	for _, r := range routes {
		if r.Name == name {
			continue
		}
		if references(r, name) {
			users = append(users, r.Name)
		}
	}
	if len(users) > 0 {
		sort.Strings(users)
		return &InUseError{Routes: users}
	}
	err = s.db.WithTx(func(tx *sql.Tx) error {
		return sqlite.DeleteRouteRow(tx, name)
	})
	if err != nil {
		return err
	}
	s.changed()
	return nil
}

func references(r route.Route, name string) bool {
	for _, f := range r.Fallbacks {
		if f == name {
			return true
		}
	}
	for _, t := range r.Targets {
		if t.Route == name {
			return true
		}
	}
	for _, key := range []string{"classifier", "decision_route"} {
		if ref, ok := r.Options[key].(string); ok && ref == name {
			return true
		}
	}
	return false
}

func write(tx *sql.Tx, r route.Route, aliases []string) error {
	targets, err := json.Marshal(route.WireTargets(r.Targets))
	if err != nil {
		return err
	}
	fallbacks := r.Fallbacks
	if fallbacks == nil {
		fallbacks = []string{}
	}
	fallbacksJSON, err := json.Marshal(fallbacks)
	if err != nil {
		return err
	}
	access := r.Access
	if access == nil {
		access = "all"
	}
	accessJSON, err := json.Marshal(access)
	if err != nil {
		return err
	}
	options := r.Options
	if options == nil {
		options = map[string]any{}
	}
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		return err
	}
	if err := sqlite.PutRoute(tx, sqlite.RouteRow{
		Name:      r.Name,
		Targets:   string(targets),
		Fallbacks: string(fallbacksJSON),
		Access:    string(accessJSON),
		Options:   string(optionsJSON),
		Enabled:   r.Enabled,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}); err != nil {
		return err
	}
	if err := sqlite.SyncAliases(tx, r.Name, aliases); err != nil {
		return err
	}
	return sqlite.CheckRouteGraph(tx)
}

func decode(row sqlite.RouteRow, aliases []string) (route.Route, error) {
	r := route.Route{
		Name:      row.Name,
		Access:    route.DecodeAccess([]byte(row.Access)),
		Options:   map[string]any{},
		Aliases:   aliases,
		Enabled:   row.Enabled,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
	if row.Targets != "" {
		if err := json.Unmarshal([]byte(row.Targets), &r.Targets); err != nil {
			return route.Route{}, err
		}
	}
	if row.Fallbacks != "" {
		if err := json.Unmarshal([]byte(row.Fallbacks), &r.Fallbacks); err != nil {
			return route.Route{}, err
		}
	}
	if row.Options != "" {
		if err := json.Unmarshal([]byte(row.Options), &r.Options); err != nil {
			return route.Route{}, err
		}
		if r.Options == nil {
			r.Options = map[string]any{}
		}
	}
	if r.Aliases == nil {
		r.Aliases = []string{}
	}
	if r.Fallbacks == nil {
		r.Fallbacks = []string{}
	}
	if r.Targets == nil {
		r.Targets = []route.Target{}
	}
	return r, nil
}

// AsNotFound reports whether err is the storage not-found sentinel.
func AsNotFound(err error) bool { return errors.Is(err, sqlite.ErrNotFound) }
