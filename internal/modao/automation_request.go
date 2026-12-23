package modao

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"sort"
	"strings"
)

func summarizeD2CRequestShape(data []byte) string {
	encoding, root, ok := decodeD2CRequestRoot(data)
	if !ok {
		return "encoding=unknown keys=[] commandKeys=[] nodeIds=[] ids=[]"
	}
	keys := sortedMapKeys(root, 12)
	commandKeys := []string{}
	commandType := ""
	if command, exists := root["command"]; exists {
		commandType = requestValueType(command)
		if object, ok := objectValue(command); ok {
			commandKeys = sortedMapKeys(object, 12)
		}
	}
	nodeCount := 0
	nodeIDs := []string{}
	if nodes, ok := root["pixTreeDslNodes"].([]any); ok {
		nodeCount = len(nodes)
		nodeIDs = collectD2CRequestIDs(nodes, 6)
	}
	if len(nodeIDs) == 0 {
		nodeIDs = []string{"none"}
	}
	ids := collectD2CRequestIDs(root, 6)
	if len(ids) == 0 {
		ids = []string{"none"}
	}
	if commandType == "" {
		commandType = "none"
	}
	return fmt.Sprintf(
		"encoding=%s keys=%v command=%s commandKeys=%v nodes=%d nodeIds=%v ids=%v",
		encoding, keys, commandType, commandKeys, nodeCount, nodeIDs, ids,
	)
}

func decodeD2CRequestRoot(data []byte) (string, map[string]any, bool) {
	var value any
	if json.Unmarshal(data, &value) == nil {
		root, ok := objectValue(value)
		return "json", root, ok
	}
	boundary := multipartBoundary(data)
	if boundary == "" {
		return "", nil, false
	}
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	for partIndex := 0; partIndex < 16; partIndex++ {
		part, err := reader.NextPart()
		if err != nil {
			return "", nil, false
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
		_ = part.Close()
		if err != nil || len(body) > 8<<20 || json.Unmarshal(body, &value) != nil {
			return "", nil, false
		}
		root, ok := objectValue(value)
		return "multipart", root, ok
	}
	return "", nil, false
}

func sortedMapKeys(value map[string]any, limit int) []string {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}

func requestValueType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "other"
	}
}

func collectD2CRequestIDs(value any, limit int) []string {
	ids := []string{}
	seen := map[string]struct{}{}
	var visit func(any)
	visit = func(current any) {
		if len(ids) >= limit {
			return
		}
		switch current := current.(type) {
		case map[string]any:
			for key, child := range current {
				if text, ok := child.(string); ok && isD2CIdentityKey(key) &&
					targetIDPattern.MatchString(text) {
					if _, exists := seen[text]; !exists {
						seen[text] = struct{}{}
						ids = append(ids, text)
					}
					continue
				}
				visit(child)
			}
		case []any:
			for _, child := range current {
				visit(child)
			}
		}
	}
	visit(value)
	sort.Strings(ids)
	return ids
}

func isD2CIdentityKey(key string) bool {
	switch key {
	case "guid", "id", "nodeId", "node_id", "frameId", "frame_id", "boardId", "board_id":
		return true
	default:
		return false
	}
}

func multipartBoundary(data []byte) string {
	end := bytes.Index(data, []byte("\r\n"))
	if end <= 2 {
		return ""
	}
	line := string(data[:end])
	if !strings.HasPrefix(line, "--") {
		return ""
	}
	boundary := strings.TrimPrefix(line, "--")
	if boundary == "" || !strings.HasPrefix(boundary, "-") {
		return ""
	}
	return boundary
}

func appendLimited(values []string, value string, limit int) []string {
	if len(values) >= limit {
		return values
	}
	return append(values, value)
}

func requestNamesBoard(data []byte, boardID string) bool {
	var value any
	if json.Unmarshal(data, &value) == nil {
		return requestJSONNamesBoard(value, boardID)
	}
	boundary := multipartBoundary(data)
	if boundary == "" {
		return false
	}
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	for partIndex := 0; partIndex < 16; partIndex++ {
		part, err := reader.NextPart()
		if err != nil {
			return false
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		// The real editor posts its DSL as the JSON "file" multipart part.
		// Decode that request body; selection state or arbitrary text must
		// never stand in for an exact node identity in the sent DSL.
		body, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
		_ = part.Close()
		if err != nil || len(body) > 8<<20 || json.Unmarshal(body, &value) != nil {
			return false
		}
		return requestJSONNamesBoard(value, boardID)
	}
	return false
}

func requestJSONNamesBoard(value any, boardID string) bool {
	root, ok := value.(map[string]any)
	if !ok {
		return false
	}
	if nodeValue, exists := root["pixTreeDslNodes"]; exists {
		nodes, ok := nodeValue.([]any)
		if !ok || len(nodes) != 1 {
			return false
		}
		node, ok := nodes[0].(map[string]any)
		if !ok {
			return false
		}
		guid, ok := node["guid"].(string)
		return ok && guid == boardID
	}
	for key, child := range root {
		if key == "id" || key == "nodeId" || key == "node_id" || key == "frameId" || key == "boardId" {
			if text, ok := child.(string); ok && text == boardID {
				return true
			}
		}
		switch child := child.(type) {
		case map[string]any:
			if requestJSONNamesBoard(child, boardID) {
				return true
			}
		case []any:
			for _, item := range child {
				if requestJSONNamesBoard(item, boardID) {
					return true
				}
			}
		}
	}
	return false
}
