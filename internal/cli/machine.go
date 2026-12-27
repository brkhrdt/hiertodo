package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"time"

	"todo/internal/config"
	"todo/internal/model"
	"todo/internal/store"
)

const (
	AppName           = "hiertodo"
	AppVersion        = "0.2.0"
	MachineAPIVersion = 1
	maxMachineReqSize = 4 * 1024 * 1024 // 4 MiB
)

var machineCapabilities = []string{
	"machine.v1",
	"multi-subtree",
	"transactional-guards",
	"inline-vocabulary",
	"atomic-sidecars",
	"meta",
}

// VersionInfo is the stable machine-readable version and capabilities handshake.
type VersionInfo struct {
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	MachineAPIVersion int      `json:"machineApiVersion"`
	Capabilities      []string `json:"capabilities"`
}

func currentVersionInfo() VersionInfo {
	caps := make([]string, len(machineCapabilities))
	copy(caps, machineCapabilities)
	return VersionInfo{
		Name:              AppName,
		Version:           AppVersion,
		MachineAPIVersion: MachineAPIVersion,
		Capabilities:      caps,
	}
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		switch a {
		case "--json":
			asJSON = true
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: todo version [--json]\n\nPrint version and machine API capabilities.")
			return ExitCodeOK
		default:
			fmt.Fprintf(stderr, "error: unknown flag %q for version\n", a)
			return ExitCodeUsage
		}
	}
	info := currentVersionInfo()
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(info); err != nil {
			fmt.Fprintf(stderr, "error encoding version: %v\n", err)
			return ExitCodeError
		}
		return ExitCodeOK
	}
	fmt.Fprintf(stdout, "todo %s (machine-api v%d)\n", info.Version, info.MachineAPIVersion)
	return ExitCodeOK
}

type machineRequest struct {
	APIVersion int                  `json:"apiVersion"`
	Op         string               `json:"op"`
	Config     *machineInlineConfig `json:"config,omitempty"`
	Scope      machineScopeReq      `json:"scope"`
	Guard      machineGuardReq      `json:"guard,omitempty"`
	Sidecars   *machineSidecarsReq  `json:"sidecars,omitempty"`
	Params     json.RawMessage      `json:"params,omitempty"`
}

type machineInlineConfig struct {
	config.InlineConfig
	MaxNoteBytes int `json:"maxNoteBytes,omitempty"`
}

type machineScopeReq struct {
	FullAccess bool    `json:"fullAccess"`
	RootIDs    []int64 `json:"rootIds,omitempty"`
}

type machineGenerationReq struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
	Value     int64  `json:"value"`
}

type machineGuardReq struct {
	ExpectedGeneration *machineGenerationReq `json:"expectedGeneration,omitempty"`
	ProtectedRootIDs   []int64               `json:"protectedRootIds,omitempty"`
	EnforceEditableIDs bool                  `json:"enforceEditableIds,omitempty"`
	EditableIDs        []int64               `json:"editableIds,omitempty"`
}

type machineSidecarsReq struct {
	Namespace      string `json:"namespace"`
	RecordCreator  *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"recordCreator,omitempty"`
	RecordActivity *struct {
		ActorID string `json:"actorId"`
		Action  string `json:"action"`
	} `json:"recordActivity,omitempty"`
}

type machineErrorDTO struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type machineResponse struct {
	APIVersion int              `json:"apiVersion"`
	OK         bool             `json:"ok"`
	Data       any              `json:"data,omitempty"`
	Error      *machineErrorDTO `json:"error,omitempty"`
}

type machineTodoDTO struct {
	ID          int64   `json:"id"`
	Topic       string  `json:"topic"`
	Description string  `json:"description"`
	ParentID    *int64  `json:"parentId"`
	ChildMode   string  `json:"childMode"`
	Position    int     `json:"position"`
	Priority    int     `json:"priority"`
	Status      string  `json:"status"`
	Deadline    *string `json:"deadline"`
	CompletedAt *string `json:"completedAt"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	DeletedAt   *string `json:"deletedAt"`
}

type machineNoteDTO struct {
	ID        int64  `json:"id"`
	TodoID    int64  `json:"todoId"`
	Content   string `json:"content"`
	CreatedAt string `json:"createdAt"`
}

type machineNoteSummaryDTO struct {
	Count      int    `json:"count"`
	LastNoteAt string `json:"lastNoteAt"`
}

type machineSearchMatchDTO struct {
	TodoID             int64            `json:"todoId"`
	MatchedTopic       bool             `json:"matchedTopic"`
	MatchedDescription bool             `json:"matchedDescription"`
	MatchedNotes       []machineNoteDTO `json:"matchedNotes"`
}

type machineParentSummaryDTO struct {
	ID        int64  `json:"id"`
	Topic     string `json:"topic"`
	ChildMode string `json:"childMode"`
}

type machineShowResultDTO struct {
	Todo        machineTodoDTO           `json:"todo"`
	Parent      *machineParentSummaryDTO `json:"parent"`
	IsScopeRoot bool                     `json:"isScopeRoot"`
	Children    []machineTodoDTO         `json:"children"`
	Notes       []machineNoteDTO         `json:"notes"`
}

func formatMachineTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func formatMachineTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatMachineTime(*t)
	return &s
}

func toTodoDTO(t *model.Todo) machineTodoDTO {
	return machineTodoDTO{
		ID:          t.ID,
		Topic:       t.Topic,
		Description: t.Description,
		ParentID:    t.ParentID,
		ChildMode:   t.ChildMode,
		Position:    t.Position,
		Priority:    t.Priority,
		Status:      t.Status,
		Deadline:    formatMachineTimePtr(t.Deadline),
		CompletedAt: formatMachineTimePtr(t.CompletedAt),
		CreatedAt:   formatMachineTime(t.CreatedAt),
		UpdatedAt:   formatMachineTime(t.UpdatedAt),
		DeletedAt:   formatMachineTimePtr(t.DeletedAt),
	}
}

func toNoteDTO(n *model.Note) machineNoteDTO {
	return machineNoteDTO{
		ID:        n.ID,
		TodoID:    n.TodoID,
		Content:   n.Content,
		CreatedAt: formatMachineTime(n.CreatedAt),
	}
}

func writeMachineResponse(stdout io.Writer, resp machineResponse) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		return ExitCodeError
	}
	return ExitCodeOK
}

func writeMachineError(stdout io.Writer, code, msg string) int {
	return writeMachineResponse(stdout, machineResponse{
		APIVersion: MachineAPIVersion,
		OK:         false,
		Error:      &machineErrorDTO{Code: code, Message: msg},
	})
}

func writeMachineStoreError(stdout io.Writer, err error) int {
	var me *store.MachineError
	if errors.As(err, &me) {
		return writeMachineError(stdout, me.Code, me.Message)
	}
	return writeMachineError(stdout, store.CodeInternal, err.Error())
}

func runMachine(dbPath, configPath string, subtreeSeen, interactive bool, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, "Usage: todo [--db PATH] machine <capabilities|exec>\n\nVersioned JSON machine interface for programmatic integrations.")
		return ExitCodeOK
	}
	sub := args[0]
	if sub == "capabilities" {
		return runVersion([]string{"--json"}, stdout, stderr)
	}
	if sub != "exec" {
		fmt.Fprintf(stderr, "error: unknown machine subcommand %q (expected capabilities or exec)\n", sub)
		return ExitCodeUsage
	}
	if len(args) > 1 {
		fmt.Fprintf(stderr, "error: unexpected arguments for machine exec\n")
		return ExitCodeUsage
	}
	if subtreeSeen {
		return writeMachineError(stdout, store.CodeInvalidParams, "--subtree is not permitted with machine exec; pass scope in JSON request")
	}
	if interactive {
		return writeMachineError(stdout, store.CodeInvalidParams, "--interactive is not permitted with machine exec")
	}

	raw, err := io.ReadAll(io.LimitReader(stdin, maxMachineReqSize+1))
	if err != nil {
		return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("read request: %v", err))
	}
	if len(raw) > maxMachineReqSize {
		return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("request exceeds maximum size of %d bytes", maxMachineReqSize))
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return writeMachineError(stdout, store.CodeInvalidParams, "empty machine request")
	}

	var req machineRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid machine request JSON: %v", err))
	}
	if req.APIVersion != MachineAPIVersion {
		return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("unsupported machine apiVersion %d (expected %d)", req.APIVersion, MachineAPIVersion))
	}

	var cfg *config.Config
	maxNoteBytes := 0
	if req.Config != nil {
		cfg, err = config.FromInline(req.Config.InlineConfig)
		if err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, err.Error())
		}
		maxNoteBytes = req.Config.MaxNoteBytes
	} else if configPath != "" {
		cfg, err = config.Load(configPath)
		if err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("load config: %v", err))
		}
	} else {
		cfg = config.Default()
	}

	resolvedDB := resolveDBPath(dbPath, cfg)
	st, err := store.OpenWithConfig(resolvedDB, cfg)
	if err != nil {
		return writeMachineError(stdout, store.CodeInternal, fmt.Sprintf("open database: %v", err))
	}
	defer func() { _ = st.Close() }()

	scope := store.MachineScope{
		FullAccess: req.Scope.FullAccess,
		RootIDs:    req.Scope.RootIDs,
	}
	guard := store.MachineGuard{
		ProtectedRootIDs:   req.Guard.ProtectedRootIDs,
		EnforceEditableIDs: req.Guard.EnforceEditableIDs,
		EditableIDs:        req.Guard.EditableIDs,
	}
	if req.Guard.ExpectedGeneration != nil {
		guard.ExpectedGeneration = &store.MachineGenerationCheck{
			Namespace: req.Guard.ExpectedGeneration.Namespace,
			Key:       req.Guard.ExpectedGeneration.Key,
			Value:     req.Guard.ExpectedGeneration.Value,
		}
	}
	var sidecars *store.MachineSidecars
	if req.Sidecars != nil {
		sidecars = &store.MachineSidecars{Namespace: req.Sidecars.Namespace}
		if req.Sidecars.RecordCreator != nil {
			sidecars.RecordCreator = &store.MachineCreatorSidecar{
				Kind: req.Sidecars.RecordCreator.Kind,
				ID:   req.Sidecars.RecordCreator.ID,
			}
		}
		if req.Sidecars.RecordActivity != nil {
			sidecars.RecordActivity = &store.MachineActivitySidecar{
				ActorID: req.Sidecars.RecordActivity.ActorID,
				Action:  req.Sidecars.RecordActivity.Action,
			}
		}
	}

	return dispatchMachineOp(st, cfg, scope, guard, sidecars, maxNoteBytes, req.Op, req.Params, stdout)
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func dispatchMachineOp(
	st *store.Store,
	cfg *config.Config,
	scope store.MachineScope,
	guard store.MachineGuard,
	sidecars *store.MachineSidecars,
	maxNoteBytes int,
	op string,
	rawParams json.RawMessage,
	stdout io.Writer,
) int {
	switch op {
	case "list":
		var p struct {
			ParentID       *int64 `json:"parentId,omitempty"`
			Depth          *int   `json:"depth,omitempty"`
			IncludeDeleted bool   `json:"includeDeleted,omitempty"`
			OnlyDeleted    bool   `json:"onlyDeleted,omitempty"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid list params: %v", err))
		}
		todos, err := st.MachineList(scope, guard, p.ParentID, p.Depth, model.ListFilter{
			IncludeDeleted: p.IncludeDeleted,
			OnlyDeleted:    p.OnlyDeleted,
		})
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		dtos := make([]machineTodoDTO, len(todos))
		for i, t := range todos {
			dtos[i] = toTodoDTO(t)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       map[string]any{"todos": dtos},
		})

	case "note_summaries":
		summaries, err := st.MachineNoteSummaries(scope, guard)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		out := make(map[string]machineNoteSummaryDTO, len(summaries))
		for id, sum := range summaries {
			out[strconv.FormatInt(id, 10)] = machineNoteSummaryDTO{
				Count:      sum.Count,
				LastNoteAt: formatMachineTime(sum.LastNoteAt),
			}
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       map[string]any{"summaries": out},
		})

	case "search":
		var p struct {
			Query          string `json:"query"`
			IncludeDeleted bool   `json:"includeDeleted,omitempty"`
			OnlyDeleted    bool   `json:"onlyDeleted,omitempty"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid search params: %v", err))
		}
		matches, err := st.MachineSearch(scope, guard, p.Query, model.ListFilter{
			IncludeDeleted: p.IncludeDeleted,
			OnlyDeleted:    p.OnlyDeleted,
		})
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		ids := make([]int64, 0, len(matches))
		for id := range matches {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		dtos := make([]machineSearchMatchDTO, 0, len(ids))
		for _, id := range ids {
			m := matches[id]
			notes := make([]machineNoteDTO, len(m.MatchedNotes))
			for i, n := range m.MatchedNotes {
				notes[i] = toNoteDTO(n)
			}
			dtos = append(dtos, machineSearchMatchDTO{
				TodoID:             m.TodoID,
				MatchedTopic:       m.MatchedTopic,
				MatchedDescription: m.MatchedDescription,
				MatchedNotes:       notes,
			})
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       map[string]any{"matches": dtos},
		})

	case "show":
		var p struct {
			ID             int64 `json:"id"`
			IncludeDeleted bool  `json:"includeDeleted,omitempty"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid show params: %v", err))
		}
		res, err := st.MachineShow(scope, guard, p.ID, p.IncludeDeleted)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		var parentDTO *machineParentSummaryDTO
		if res.Parent != nil {
			parentDTO = &machineParentSummaryDTO{
				ID:        res.Parent.ID,
				Topic:     res.Parent.Topic,
				ChildMode: res.Parent.ChildMode,
			}
		}
		children := make([]machineTodoDTO, len(res.Children))
		for i, c := range res.Children {
			children[i] = toTodoDTO(c)
		}
		notes := make([]machineNoteDTO, len(res.Notes))
		for i, n := range res.Notes {
			notes[i] = toNoteDTO(n)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: machineShowResultDTO{
				Todo:        toTodoDTO(res.Todo),
				Parent:      parentDTO,
				IsScopeRoot: res.IsScopeRoot,
				Children:    children,
				Notes:       notes,
			},
		})

	case "add":
		var p struct {
			Topic       string  `json:"topic"`
			Description string  `json:"description,omitempty"`
			ParentID    *int64  `json:"parentId,omitempty"`
			ChildMode   string  `json:"childMode,omitempty"`
			Position    *int    `json:"position,omitempty"`
			Priority    *int    `json:"priority,omitempty"`
			Status      string  `json:"status,omitempty"`
			Deadline    *string `json:"deadline,omitempty"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid add params: %v", err))
		}
		priority := cfg.DefaultPriorityValue()
		if p.Priority != nil {
			priority = *p.Priority
		}
		var dl *time.Time
		if p.Deadline != nil {
			parsed, err := model.ParseDeadline(*p.Deadline)
			if err != nil {
				return writeMachineError(stdout, store.CodeInvalidParams, err.Error())
			}
			dl = parsed
		}
		created, err := st.MachineCreate(scope, guard, sidecars, model.CreateInput{
			Topic:       p.Topic,
			Description: p.Description,
			ParentID:    p.ParentID,
			ChildMode:   p.ChildMode,
			Position:    p.Position,
			Priority:    priority,
			Status:      p.Status,
			Deadline:    dl,
		})
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       toTodoDTO(created),
		})

	case "update":
		var p struct {
			ID          int64   `json:"id"`
			Topic       *string `json:"topic,omitempty"`
			Description *string `json:"description,omitempty"`
			ChildMode   *string `json:"childMode,omitempty"`
			SetParent   bool    `json:"setParent,omitempty"`
			ParentID    *int64  `json:"parentId,omitempty"`
			Position    *int    `json:"position,omitempty"`
			Priority    *int    `json:"priority,omitempty"`
			Status      *string `json:"status,omitempty"`
			SetDeadline bool    `json:"setDeadline,omitempty"`
			Deadline    *string `json:"deadline,omitempty"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid update params: %v", err))
		}
		var dl *time.Time
		if p.SetDeadline && p.Deadline != nil {
			parsed, err := model.ParseDeadline(*p.Deadline)
			if err != nil {
				return writeMachineError(stdout, store.CodeInvalidParams, err.Error())
			}
			dl = parsed
		}
		updated, err := st.MachineUpdate(scope, guard, sidecars, p.ID, model.UpdateInput{
			Topic:       p.Topic,
			Description: p.Description,
			ChildMode:   p.ChildMode,
			SetParent:   p.SetParent,
			ParentID:    p.ParentID,
			Position:    p.Position,
			Priority:    p.Priority,
			Status:      p.Status,
			SetDeadline: p.SetDeadline,
			Deadline:    dl,
		})
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       toTodoDTO(updated),
		})

	case "done":
		var p struct {
			ID int64 `json:"id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid done params: %v", err))
		}
		todo, changed, err := st.MachineMarkDone(scope, guard, sidecars, p.ID)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todo":    toTodoDTO(todo),
				"changed": changed,
			},
		})

	case "reopen":
		var p struct {
			ID int64 `json:"id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid reopen params: %v", err))
		}
		todo, changed, err := st.MachineReopen(scope, guard, sidecars, p.ID)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todo":    toTodoDTO(todo),
				"changed": changed,
			},
		})

	case "note":
		var p struct {
			TodoID  int64  `json:"todoId"`
			Content string `json:"content"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid note params: %v", err))
		}
		note, err := st.MachineAddNote(scope, guard, sidecars, p.TodoID, p.Content, maxNoteBytes)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data:       toNoteDTO(note),
		})

	case "remove":
		var p struct {
			ID int64 `json:"id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid remove params: %v", err))
		}
		affected, err := st.MachineSoftDelete(scope, guard, p.ID)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"id":       p.ID,
				"affected": affected,
			},
		})

	case "purge":
		var p struct {
			ID int64 `json:"id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid purge params: %v", err))
		}
		if err := st.MachinePurge(scope, guard, p.ID); err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"id":     p.ID,
				"purged": true,
			},
		})

	case "restore":
		var p struct {
			ID int64 `json:"id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid restore params: %v", err))
		}
		affected, err := st.MachineRestore(scope, guard, sidecars, p.ID)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"id":       p.ID,
				"affected": affected,
			},
		})

	case "meta_set":
		var p struct {
			TodoID int64  `json:"todoId"`
			Key    string `json:"key"`
			Value  string `json:"value"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid meta_set params: %v", err))
		}
		if err := st.MachineMetaSet(scope, guard, sidecars, p.TodoID, p.Key, p.Value); err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todoId": p.TodoID,
				"key":    p.Key,
				"value":  p.Value,
			},
		})

	case "meta_get":
		var p struct {
			TodoID int64  `json:"todoId"`
			Key    string `json:"key"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid meta_get params: %v", err))
		}
		value, err := st.MachineMetaGet(scope, guard, p.TodoID, p.Key)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todoId": p.TodoID,
				"key":    p.Key,
				"value":  value,
			},
		})

	case "meta_list":
		var p struct {
			TodoID int64 `json:"todoId"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid meta_list params: %v", err))
		}
		entries, err := st.MachineMetaList(scope, guard, p.TodoID)
		if err != nil {
			return writeMachineStoreError(stdout, err)
		}
		type metaEntryDTO struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		dtos := make([]metaEntryDTO, len(entries))
		for i, e := range entries {
			dtos[i] = metaEntryDTO{Key: e.Key, Value: e.Value}
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todoId":  p.TodoID,
				"entries": dtos,
			},
		})

	case "meta_remove":
		var p struct {
			TodoID int64  `json:"todoId"`
			Key    string `json:"key"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("invalid meta_remove params: %v", err))
		}
		if err := st.MachineMetaRemove(scope, guard, sidecars, p.TodoID, p.Key); err != nil {
			return writeMachineStoreError(stdout, err)
		}
		return writeMachineResponse(stdout, machineResponse{
			APIVersion: MachineAPIVersion,
			OK:         true,
			Data: map[string]any{
				"todoId":  p.TodoID,
				"key":     p.Key,
				"removed": true,
			},
		})

	default:
		return writeMachineError(stdout, store.CodeInvalidParams, fmt.Sprintf("unknown machine op %q", op))
	}
}
