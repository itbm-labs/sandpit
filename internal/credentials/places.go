package credentials

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The places of a custom secret.
//
// The gateway replaces the placeholder of a custom secret only in the places
// of its definition (Custom.Places). A request with the placeholder in
// another place, and with no placeholder in a place of the definition,
// cannot work: the server gets the placeholder. The gateway blocks it with a
// *PlaceError, so that the user sees the reason. When the placeholder is
// also in a place of the definition, the request goes, and the other
// placeholder stays as it is. So the text of a chat with a model, which can
// have the placeholder, does not block the chat.

// PlaceError tells that a request has the placeholder of a custom secret
// only in a place that the definition of the secret does not have. The text
// has no value and no placeholder.
type PlaceError struct {
	Scope string
	Name  string
	// Place is the place of the placeholder in the request.
	Place string
	// Places are the places of the definition.
	Places []string
}

func (e *PlaceError) Error() string {
	return fmt.Sprintf("the request has the placeholder of the custom secret %s in the %s, but the gateway writes the value only in the %s", e.Name, e.Place, joinAnd(e.Places))
}

// Command returns the command that adds the place to the definition and
// keeps the value and the other parts of the definition.
func (e *PlaceError) Command() string {
	places := slices.DeleteFunc(CustomPlaces(), func(p string) bool { return p != e.Place && !slices.Contains(e.Places, p) })
	return "sandpit secret set-custom " + e.Name + " --in " + strings.Join(places, ",") + " --keep-value" + secrets.ScopeFlag(e.Scope)
}

// joinAnd joins words with commas and "and".
func joinAnd(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// customPlace returns the *PlaceError of a request that has the placeholder
// of the custom secret owner o only in a place that o does not bind, or nil.
// The body is not read yet: with inBody, the error applies only when the
// body has the placeholder.
func customPlace(r *http.Request, o value) (e *PlaceError, inBody bool) {
	if o.b.Placeholder == "" || customUsed(r, o) {
		return nil, false
	}
	e = &PlaceError{Scope: o.scope, Name: o.b.Service, Places: o.places}
	switch {
	case customInHeader(r, o):
		e.Place = PlaceHeader
	case customInQuery(r, o):
		e.Place = PlaceQuery
	case customBody(r):
		e.Place = PlaceBody
		return e, true
	default:
		return nil, false
	}
	return e, false
}
