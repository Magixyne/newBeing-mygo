package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

const maxAlphaSessions = 5000
const maxAlphaCells = 8_000_000

var (
	alphaFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	alphaLabel     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,23}$`)
)

func ValidateAlphaDataset(data AlphaDataset) error {
	if strings.TrimSpace(data.Name) == "" || len(data.Name) > 200 ||
		!alphaLabel.MatchString(data.Currency) || strings.TrimSpace(data.Source) == "" || len(data.Source) > 1000 {
		return errors.New("an AlphaLab dataset requires a name, one uppercase currency and a source")
	}
	if len(data.Sessions) < 2 || len(data.Sessions) > maxAlphaSessions {
		return fmt.Errorf("an AlphaLab dataset must contain 2–%d sessions", maxAlphaSessions)
	}
	assets := make(map[string]struct{})
	var previous AlphaSession
	for _, session := range data.Sessions {
		_, validDate := parseAlphaDate(session.Date)
		if !validDate || session.Date <= previous.Date ||
			session.OpenAt.IsZero() || !session.OpenAt.Before(session.CloseAt) || previous.CloseAt.After(session.OpenAt) {
			return fmt.Errorf("invalid or overlapping session %q: supply ordered dates and exchange open/close times", session.Date)
		}
		for id, obs := range session.Assets {
			fail := func(detail string) error { return fmt.Errorf("%s %q: %s", session.Date, id, detail) }
			if strings.TrimSpace(id) == "" || len(id) > 128 || len(obs.Source) > 1000 {
				return fail("invalid instrument ID or observation source")
			}
			assets[id] = struct{}{}
			if len(assets) > maxAlphaCells/len(data.Sessions) {
				return fmt.Errorf("AlphaLab session × instrument grid exceeds %d cells", maxAlphaCells)
			}
			if obs.Open != nil && (!Finite(*obs.Open) || *obs.Open <= 0) {
				return fail("the recorded opening price must be positive and finite")
			}
			if len(obs.Values)+len(obs.Groups)+len(obs.Universes) != 0 && obs.AvailableAt.IsZero() {
				return fail("features, classifications and membership require available_at")
			}
			for name, value := range obs.Values {
				if !alphaFieldName.MatchString(name) || value != nil && !Finite(*value) {
					return fail(fmt.Sprintf("invalid numeric feature %q", name))
				}
			}
			for name, group := range obs.Groups {
				if !alphaFieldName.MatchString(name) || len(group) > 120 {
					return fail(fmt.Sprintf("invalid classification %q", name))
				}
			}
			for _, name := range obs.Universes {
				if name == "ALL" || !alphaLabel.MatchString(name) {
					return fail(fmt.Sprintf("invalid universe membership %q", name))
				}
			}
		}
		previous = session
	}
	if len(assets) < 2 {
		return errors.New("an AlphaLab dataset requires at least two instruments")
	}
	return nil
}

// newAlphaGrid exposes each observation to its own closing signal only if its
// features were available at that close. Opening prices are separate evidence.
func newAlphaGrid(ctx context.Context, data AlphaDataset, end int, universe string, pasteurize bool) (alphaGrid, error) {
	sessions := data.Sessions[:end]
	assets := make(map[string]int)
	fields := map[string]bool{"open": true}
	groups := make(map[string]bool)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return alphaGrid{}, err
		}
		for id, obs := range session.Assets {
			assets[id] = 0
			for name := range obs.Values {
				fields[name] = true
			}
			for name := range obs.Groups {
				groups[name] = true
			}
		}
	}
	ids := make([]string, 0, len(assets))
	for id := range assets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for i, id := range ids {
		assets[id] = i
	}
	width := len(ids)
	if width == 0 {
		return alphaGrid{}, errors.New("no instruments are recorded before the simulation end")
	}
	members := make([]bool, len(sessions)*width)
	allowed := members
	includeOutside := !pasteurize && universe != "ALL"
	if includeOutside {
		allowed = make([]bool, len(members))
	}
	knownUniverse := universe == "ALL"
	for row, session := range sessions {
		if err := ctx.Err(); err != nil {
			return alphaGrid{}, err
		}
		for id, obs := range session.Assets {
			available := alphaAvailable(obs, session)
			present := available || obs.Open != nil
			member := present && (universe == "ALL" || available && slices.Contains(obs.Universes, universe))
			index := row*width + assets[id]
			members[index] = member
			if includeOutside {
				allowed[index] = present
			}
			knownUniverse = knownUniverse || member
		}
	}
	if !knownUniverse {
		return alphaGrid{}, fmt.Errorf("no point-in-time membership is recorded for %s", universe)
	}
	in := alphaInputs{rows: len(sessions), cols: width, allowed: allowed}
	in.field = func(name string) ([]float64, bool) {
		if !fields[name] {
			return nil, false
		}
		values := make([]float64, len(members))
		for i := range values {
			values[i] = math.NaN()
		}
		for row, session := range sessions {
			if ctx.Err() != nil {
				break
			}
			for id, obs := range session.Assets {
				index := row*width + assets[id]
				if pasteurize && !members[index] {
					continue
				}
				if value, specified := obs.Values[name]; specified {
					if value != nil && alphaAvailable(obs, session) {
						values[index] = *value
					}
				} else if name == "open" && obs.Open != nil {
					values[index] = *obs.Open
				}
			}
		}
		return values, true
	}
	in.group = func(name string) ([]string, bool) {
		if !groups[name] {
			return nil, false
		}
		labels := make([]string, len(members))
		for row, session := range sessions {
			if ctx.Err() != nil {
				break
			}
			for id, obs := range session.Assets {
				if alphaAvailable(obs, session) {
					labels[row*width+assets[id]] = obs.Groups[name]
				}
			}
		}
		return labels, true
	}
	return alphaGrid{assets: ids, members: members, inputs: in}, nil
}

func alphaAvailable(obs AlphaObservation, session AlphaSession) bool {
	return !obs.AvailableAt.IsZero() && !obs.AvailableAt.After(session.CloseAt)
}
