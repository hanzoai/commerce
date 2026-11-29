package http

type Error struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
	// Fields is the reason per field of a validation error ({"field": "reason"}).
	Fields map[string]string `json:"fields,omitempty"`
}

func (e Error) Error() string {
	return e.Message
}
