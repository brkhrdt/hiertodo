package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"todo/internal/store"
)

func printMetaUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  todo meta set [--json] <id> <key> <value>
  todo meta get [--json] <id> <key>
  todo meta list [--json] <id>
  todo meta remove [--json] <id> <key>

Manage arbitrary case-sensitive key/value metadata attached to a todo.

Subcommands:
  set      Set or replace a metadata key on a todo
  get      Read a single metadata key from a todo
  list     List all metadata keys and values on a todo (alias: ls)
  remove   Remove a metadata key from a todo (aliases: rm, del, delete, unset)

Use '--' before keys or values starting with '-' (e.g., todo meta set 1 -- key -value).
`)
}

func newMetaSetFlagSet(out io.Writer, asJSON *bool) *flag.FlagSet {
	fs := newFlagSet("meta set", out, "Usage: todo meta set [--json] <id> <key> <value>")
	if asJSON == nil {
		asJSON = new(bool)
	}
	fs.BoolVar(asJSON, "json", false, "output result as JSON")
	return fs
}

func newMetaGetFlagSet(out io.Writer, asJSON *bool) *flag.FlagSet {
	fs := newFlagSet("meta get", out, "Usage: todo meta get [--json] <id> <key>")
	if asJSON == nil {
		asJSON = new(bool)
	}
	fs.BoolVar(asJSON, "json", false, "output result as JSON")
	return fs
}

func newMetaListFlagSet(out io.Writer, asJSON *bool) *flag.FlagSet {
	fs := newFlagSet("meta list", out, "Usage: todo meta list [--json] <id>")
	if asJSON == nil {
		asJSON = new(bool)
	}
	fs.BoolVar(asJSON, "json", false, "output result as JSON")
	return fs
}

func newMetaRemoveFlagSet(out io.Writer, asJSON *bool) *flag.FlagSet {
	fs := newFlagSet("meta remove", out, "Usage: todo meta remove [--json] <id> <key>")
	if asJSON == nil {
		asJSON = new(bool)
	}
	fs.BoolVar(asJSON, "json", false, "output result as JSON")
	return fs
}

func writeJSON(w io.Writer, v interface{}) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func runMeta(st *store.Store, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: todo meta <set|get|list|remove> ...")
	}

	subcmd := args[0]
	subArgs := args[1:]

	switch subcmd {
	case "-h", "--help", "help":
		if len(subArgs) > 0 {
			switch subArgs[0] {
			case "set":
				_ = newMetaSetFlagSet(stdout, nil).Parse([]string{"--help"})
				return nil
			case "get":
				_ = newMetaGetFlagSet(stdout, nil).Parse([]string{"--help"})
				return nil
			case "list", "ls":
				_ = newMetaListFlagSet(stdout, nil).Parse([]string{"--help"})
				return nil
			case "remove", "rm", "del", "delete", "unset":
				_ = newMetaRemoveFlagSet(stdout, nil).Parse([]string{"--help"})
				return nil
			default:
				return fmt.Errorf("unknown meta subcommand %q (expected set, get, list, or remove)", subArgs[0])
			}
		}
		printMetaUsage(stdout)
		return nil
	case "set":
		return runMetaSet(st, subArgs, stdout, stderr)
	case "get":
		return runMetaGet(st, subArgs, stdout, stderr)
	case "list", "ls":
		return runMetaList(st, subArgs, stdout, stderr)
	case "remove", "rm", "del", "delete", "unset":
		return runMetaRemove(st, subArgs, stdout, stderr)
	default:
		return fmt.Errorf("unknown meta subcommand %q (expected set, get, list, or remove)", subcmd)
	}
}

func runMetaSet(st *store.Store, args []string, stdout, stderr io.Writer) error {
	var asJSON bool
	fs := newMetaSetFlagSet(stderr, &asJSON)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return fmt.Errorf("usage: todo meta set [--json] <id> <key> <value>")
	}
	id, err := parseID(fs.Arg(0))
	if err != nil {
		return err
	}
	key := fs.Arg(1)
	value := fs.Arg(2)

	if err := st.SetMetadata(id, key, value); err != nil {
		return err
	}
	if asJSON {
		return writeJSON(stdout, struct {
			TodoID int64  `json:"todo_id"`
			Key    string `json:"key"`
			Value  string `json:"value"`
		}{
			TodoID: id,
			Key:    key,
			Value:  value,
		})
	}
	fmt.Fprintf(stdout, "Set metadata %q on todo #%d\n", key, id)
	return nil
}

func runMetaGet(st *store.Store, args []string, stdout, stderr io.Writer) error {
	var asJSON bool
	fs := newMetaGetFlagSet(stderr, &asJSON)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: todo meta get [--json] <id> <key>")
	}
	id, err := parseID(fs.Arg(0))
	if err != nil {
		return err
	}
	key := fs.Arg(1)

	value, err := st.GetMetadata(id, key)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(stdout, struct {
			TodoID int64  `json:"todo_id"`
			Key    string `json:"key"`
			Value  string `json:"value"`
		}{
			TodoID: id,
			Key:    key,
			Value:  value,
		})
	}
	fmt.Fprintln(stdout, value)
	return nil
}

func runMetaList(st *store.Store, args []string, stdout, stderr io.Writer) error {
	var asJSON bool
	fs := newMetaListFlagSet(stderr, &asJSON)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: todo meta list [--json] <id>")
	}
	id, err := parseID(fs.Arg(0))
	if err != nil {
		return err
	}

	entries, err := st.ListMetadata(id)
	if err != nil {
		return err
	}
	if asJSON {
		metaMap := make(map[string]string, len(entries))
		for _, e := range entries {
			metaMap[e.Key] = e.Value
		}
		return writeJSON(stdout, struct {
			TodoID   int64             `json:"todo_id"`
			Metadata map[string]string `json:"metadata"`
		}{
			TodoID:   id,
			Metadata: metaMap,
		})
	}
	if len(entries) == 0 {
		fmt.Fprintf(stdout, "No metadata for todo #%d.\n", id)
		return nil
	}
	for _, e := range entries {
		fmt.Fprintf(stdout, "%s=%s\n", e.Key, e.Value)
	}
	return nil
}

func runMetaRemove(st *store.Store, args []string, stdout, stderr io.Writer) error {
	var asJSON bool
	fs := newMetaRemoveFlagSet(stderr, &asJSON)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: todo meta remove [--json] <id> <key>")
	}
	id, err := parseID(fs.Arg(0))
	if err != nil {
		return err
	}
	key := fs.Arg(1)

	if err := st.RemoveMetadata(id, key); err != nil {
		return err
	}
	if asJSON {
		return writeJSON(stdout, struct {
			TodoID  int64  `json:"todo_id"`
			Key     string `json:"key"`
			Removed bool   `json:"removed"`
		}{
			TodoID:  id,
			Key:     key,
			Removed: true,
		})
	}
	fmt.Fprintf(stdout, "Removed metadata %q from todo #%d\n", key, id)
	return nil
}
