package config

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

const finalNotice = "final"

var (
	durationPattern = regexp.MustCompile(`^([0-9]+)([hdw])$`)
	byteOrderMark   = []byte("\ufeff")
)

func decodeStrict[T Config | RepositoryConfig](data []byte, into *T) error {
	data = bytes.TrimPrefix(data, byteOrderMark)
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return withoutSource(err)
	}
	documents := 0
	for _, document := range file.Docs {
		if document.Body == nil || document.Body.Type() == ast.CommentType {
			continue
		}
		documents++
		if err := requireStringKeys(document.Body); err != nil {
			return err
		}
	}
	switch {
	case documents == 0:
		return nil
	case documents > 1:
		return errors.New("only one YAML document is allowed")
	}
	if err := yaml.NewDecoder(bytes.NewReader(data), yaml.Strict()).Decode(into); err != nil {
		return withoutSource(err)
	}
	return nil
}

func withoutSource(err error) error {
	return errors.New(yaml.FormatError(err, false, false))
}

func messageWithoutPosition(err error) string {
	var located yaml.Error
	if errors.As(err, &located) {
		return located.GetMessage()
	}
	return err.Error()
}

func requireStringKeys(body ast.Node) error {
	for _, node := range ast.Filter(ast.MappingValueType, body) {
		entry, ok := node.(*ast.MappingValueNode)
		if !ok {
			continue
		}
		switch entry.Key.(type) {
		case *ast.StringNode, *ast.MergeKeyNode:
		default:
			position := entry.Key.GetToken().Position
			return fmt.Errorf("line %d: mapping key %q is not a string", position.Line, entry.Key.GetToken().Value)
		}
	}
	return nil
}

func parseDuration(text string) (Duration, error) {
	invalid := fmt.Errorf("invalid duration %q: want a whole number followed by h, d or w", text)
	parts := durationPattern.FindStringSubmatch(text)
	if parts == nil {
		return 0, invalid
	}
	unit := time.Hour
	switch parts[2] {
	case "d":
		unit = 24 * time.Hour
	case "w":
		unit = 7 * 24 * time.Hour
	}
	count, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || count > math.MaxInt64/int64(unit) {
		return 0, fmt.Errorf("invalid duration %q: too large", text)
	}
	return Duration(time.Duration(count) * unit), nil
}

func (d *Duration) UnmarshalYAML(data []byte) error {
	var text string
	if err := yaml.Unmarshal(data, &text); err != nil {
		return fmt.Errorf("invalid duration: %s", messageWithoutPosition(err))
	}
	parsed, err := parseDuration(text)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

func (n *Notices) UnmarshalYAML(data []byte) error {
	var entries []string
	if err := yaml.Unmarshal(data, &entries); err != nil {
		return fmt.Errorf("invalid notices: %s", messageWithoutPosition(err))
	}
	var parsed Notices
	for _, entry := range entries {
		if entry == finalNotice {
			if parsed.Final {
				return errors.New("invalid notices: final is listed twice")
			}
			parsed.Final = true
			continue
		}
		duration, err := parseDuration(entry)
		if err != nil {
			return fmt.Errorf("invalid notices: %w", err)
		}
		parsed.Durations = append(parsed.Durations, duration)
	}
	*n = parsed
	return nil
}
