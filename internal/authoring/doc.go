// Package authoring is the editing and checking behind the local authoring page, with no HTTP in it: the objects of a set
// of config files, read from their YAML, and the line of the file that holds a path a problem names; and the Session, which
// holds the set in memory with its revisions and the person's own event, and checks it through the engine of
// agent-kourier try, which decides every problem and verdict.
package authoring
