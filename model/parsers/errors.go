package parsers

import "fmt"

// ToolCallParseError is returned when the model wrote a tool call that
// cannot be read. Content is the raw call text so a client can inspect or
// repair it.
type ToolCallParseError struct {
	Content string
	Err     error
}

func (e *ToolCallParseError) Error() string {
	switch {
	case e == nil:
		return "malformed tool call"
	case e.Err != nil && e.Content != "":
		return fmt.Sprintf("malformed tool call: %s: %s", e.Err.Error(), e.Content)
	case e.Err != nil:
		return fmt.Sprintf("malformed tool call: %s", e.Err.Error())
	case e.Content != "":
		return fmt.Sprintf("malformed tool call: %s", e.Content)
	default:
		return "malformed tool call"
	}
}

func (e *ToolCallParseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
