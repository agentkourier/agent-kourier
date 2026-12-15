package v1alpha1

// FieldError is a problem with one field of an object: the field's path, as "spec.chat.triggers[0].match.text", and what is
// wrong with it. Validate reports each problem that names a field as one, so a caller reads the path as a value rather than
// from the text; a problem that names no field is a plain error.
type FieldError struct {
	// Path is the field, in the notation of the problem's text: dotted names, with [i] for an item of a list.
	Path string
	// Message says what is wrong with the field.
	Message string
}

// Error returns the problem as its text has always read: "path: message".
func (e *FieldError) Error() string { return e.Path + ": " + e.Message }
