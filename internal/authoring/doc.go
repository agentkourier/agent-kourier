// Package authoring is the editing and checking behind the local authoring page, with no HTTP in it: the objects of a set
// of config files, read from their YAML, and the line of the file that holds a path a problem names; the Session, which
// holds the set in memory with its revisions and the person's own event, and checks it through the engine of
// agent-kourier try, which decides every problem and verdict; and the save, which shows the diff of each file against the
// directory and writes the changed files, putting back those it replaced when one fails.
//
// The form of a Binding (Form) is read from its YAML too, with the choices it offers from the broker's own lists, and its edits are
// made in the file's text (Edit) so that every byte they do not change stays as it was.
package authoring
