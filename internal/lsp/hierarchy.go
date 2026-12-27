package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// The protocol's numbers for the kinds of hierarchy items.
const (
	classKind     = 5
	interfaceKind = 11
	functionKind  = 12
	variableKind  = 13
)

// hierarchyItem is an item of the call or the type hierarchy. Its ranges are
// both that of the name, where later requests about it point.
type hierarchyItem struct {
	Name           string `json:"name"`
	Kind           int    `json:"kind"`
	Detail         string `json:"detail,omitempty"`
	URI            string `json:"uri"`
	Range          span   `json:"range"`
	SelectionRange span   `json:"selectionRange"`
}

type incomingCall struct {
	From       hierarchyItem `json:"from"`
	FromRanges []span        `json:"fromRanges"`
}

type outgoingCall struct {
	To         hierarchyItem `json:"to"`
	FromRanges []span        `json:"fromRanges"`
}

func (s *server) implementation(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.declarations(ctx, snap, params, (*navigation.Snapshot).Implementations)
}

// positionOf is the place the request of params points at.
func (s *server) positionOf(snap *navigation.Snapshot, params json.RawMessage) (path string, offset int, err error) {
	var p positionParams

	err = json.Unmarshal(params, &p)
	if err != nil {
		return "", 0, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	return s.place(snap, p.TextDocument.URI, p.Position)
}

// itemOf is the place of the item of params.
func (s *server) itemOf(snap *navigation.Snapshot, params json.RawMessage) (item hierarchyItem, path string, offset int, err error) {
	var p struct {
		Item hierarchyItem `json:"item"`
	}

	err = json.Unmarshal(params, &p)
	if err != nil {
		return item, "", 0, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err = s.place(snap, p.Item.URI, p.Item.SelectionRange.Start)

	return p.Item, path, offset, err
}

// items places each of n items, described by item without its ranges.
func (s *server) items(snap *navigation.Snapshot, n int, item func(i int) (hierarchyItem, navigation.Location)) ([]hierarchyItem, error) {
	out := make([]hierarchyItem, n)
	at := make([]navigation.Location, n)

	for i := range n {
		out[i], at[i] = item(i)
	}

	locations, err := s.locations(snap, at)
	if err != nil {
		return nil, err
	}

	for i, l := range locations {
		out[i].URI, out[i].Range, out[i].SelectionRange = l.URI, l.Range, l.Range
	}

	return out, nil
}

func (s *server) prepareTypeHierarchy(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	path, offset, err := s.positionOf(snap, params)
	if err != nil {
		return nil, err
	}

	found, err := snap.TypeAt(ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []hierarchyItem{}, nil
	}

	if err != nil {
		return nil, err
	}

	return s.typeItems(snap, []navigation.TypeItem{*found})
}

func (s *server) typeItems(snap *navigation.Snapshot, found []navigation.TypeItem) ([]hierarchyItem, error) {
	return s.items(snap, len(found), func(i int) (hierarchyItem, navigation.Location) {
		kind := classKind
		if found[i].Interface {
			kind = interfaceKind
		}

		return hierarchyItem{Name: found[i].Name, Kind: kind, Detail: found[i].Package}, found[i].At
	})
}

func (s *server) supertypes(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.relatedTypes(ctx, snap, params, (*navigation.Snapshot).Supertypes)
}

func (s *server) subtypes(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.relatedTypes(ctx, snap, params, (*navigation.Snapshot).Subtypes)
}

func (s *server) relatedTypes(
	ctx context.Context, snap *navigation.Snapshot, params json.RawMessage,
	find func(snap *navigation.Snapshot, ctx context.Context, path string, offset int, name string) ([]navigation.TypeItem, error),
) (any, error) {
	item, path, offset, err := s.itemOf(snap, params)
	if err != nil {
		return nil, err
	}

	found, err := find(snap, ctx, path, offset, item.Name)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []hierarchyItem{}, nil
	}

	if err != nil {
		return nil, err
	}

	return s.typeItems(snap, found)
}

func (s *server) prepareCallHierarchy(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	path, offset, err := s.positionOf(snap, params)
	if err != nil {
		return nil, err
	}

	found, err := snap.FunctionAt(ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []hierarchyItem{}, nil
	}

	if err != nil {
		return nil, err
	}

	return s.callItems(snap, []navigation.Call{{Node: *found}})
}

// callItems are the items at the other end of calls.
func (s *server) callItems(snap *navigation.Snapshot, calls []navigation.Call) ([]hierarchyItem, error) {
	return s.items(snap, len(calls), func(i int) (hierarchyItem, navigation.Location) {
		node := calls[i].Node
		item := hierarchyItem{Name: node.Name, Kind: functionKind, Detail: filepath.Base(node.At.Path)}

		if node.Variable {
			item.Kind = variableKind
		}

		if node.Package != "" {
			item.Detail = node.Package + " • " + item.Detail
		}

		return item, node.At.Location
	})
}

// sites are the ranges of calls, which are all in one file.
func (s *server) sites(snap *navigation.Snapshot, sites []navigation.Site) ([]span, error) {
	at := make([]navigation.Location, len(sites))
	for i, site := range sites {
		at[i] = site.Location
	}

	locations, err := s.locations(snap, at)
	if err != nil {
		return nil, err
	}

	out := make([]span, len(locations))
	for i, l := range locations {
		out[i] = l.Range
	}

	return out, nil
}

// calls answers a call hierarchy request with what find reports for its item.
func (s *server) calls(
	ctx context.Context, snap *navigation.Snapshot, params json.RawMessage,
	find func(snap *navigation.Snapshot, ctx context.Context, path string, offset int) ([]navigation.Call, error),
) (items []hierarchyItem, ranges [][]span, err error) {
	_, path, offset, err := s.itemOf(snap, params)
	if err != nil {
		return nil, nil, err
	}

	found, err := find(snap, ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return nil, nil, nil
	}

	if err != nil {
		return nil, nil, err
	}

	items, err = s.callItems(snap, found)
	if err != nil {
		return nil, nil, err
	}

	ranges = make([][]span, len(found))
	for i, call := range found {
		ranges[i], err = s.sites(snap, call.Sites)
		if err != nil {
			return nil, nil, err
		}
	}

	return items, ranges, nil
}

func (s *server) incomingCalls(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	items, ranges, err := s.calls(ctx, snap, params, (*navigation.Snapshot).IncomingCalls)
	if err != nil {
		return nil, err
	}

	out := make([]incomingCall, len(items))
	for i := range items {
		out[i] = incomingCall{From: items[i], FromRanges: ranges[i]}
	}

	return out, nil
}

func (s *server) outgoingCalls(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	items, ranges, err := s.calls(ctx, snap, params, (*navigation.Snapshot).OutgoingCalls)
	if err != nil {
		return nil, err
	}

	out := make([]outgoingCall, len(items))
	for i := range items {
		out[i] = outgoingCall{To: items[i], FromRanges: ranges[i]}
	}

	return out, nil
}
