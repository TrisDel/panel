package broker

import "encoding/json"

func marshalArgs(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func unmarshalResult(raw json.RawMessage, out any) error {
	return json.Unmarshal(raw, out)
}
