package localcmd

import "encoding/json"

// toWire converts a daemon value to its apiclient mirror through JSON, the
// way it would cross the API, so local commands print with the same code as
// the API clients. TestWireMatchesDomain in internal/api keeps the shapes
// equal.
func toWire[T any](v any) (*T, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
