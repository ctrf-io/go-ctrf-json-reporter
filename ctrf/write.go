package ctrf

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/google/uuid"
)

const indentUnit = "  "

// encodeStreaming writes report as [json.Encoder] would, without holding the encoded tests in memory.
//
// It encodes a copy of the report whose tests are replaced by one placeholder test,
// then writes that document with the placeholder array replaced by each test, encoded one at a time.
// The bytes are identical to [json.Encoder.Encode], with [json.Encoder.SetIndent]("", "  ") when pretty is set.
func encodeStreaming(w io.Writer, report *Report, pretty bool) error {
	token := "ctrf-tests-placeholder-" + uuid.NewString()
	shell := *report
	results := *report.Results
	results.Tests = []*TestResult{{Name: token}}
	shell.Results = &results

	var doc []byte
	var err error
	if pretty {
		doc, err = json.MarshalIndent(&shell, "", indentUnit)
	} else {
		doc, err = json.Marshal(&shell)
	}
	if err != nil {
		return err
	}

	start, end, indent, err := placeholderArray(doc, token)
	if err != nil {
		return err
	}

	// bufio.Writer keeps the first write error and returns it from Flush.
	out := bufio.NewWriter(w)
	_, _ = out.Write(doc[:start])
	if err := writeTests(out, report.Results.Tests, pretty, indent); err != nil {
		return err
	}
	_, _ = out.Write(doc[end:])
	_ = out.WriteByte('\n')

	return out.Flush()
}

// placeholderArray locates the tests array holding the placeholder test.
//
// It returns the offsets of the array, from "[" to just after "]",
// and the indentation of the line holding the "tests" key.
func placeholderArray(doc []byte, token string) (start, end int, indent []byte, err error) {
	at := bytes.Index(doc, []byte(token))
	if at < 0 {
		return 0, 0, nil, errors.New("tests placeholder not found")
	}
	start = bytes.LastIndexByte(doc[:at], '[')
	closing := bytes.IndexByte(doc[at:], ']')
	if start < 0 || closing < 0 {
		return 0, 0, nil, errors.New("tests placeholder array not found")
	}
	end = at + closing + 1

	lineStart := bytes.LastIndexByte(doc[:start], '\n') + 1
	line := doc[lineStart:start]

	return start, end, line[:len(line)-len(bytes.TrimLeft(line, " "))], nil
}

// writeTests writes tests as a JSON array, the way [json.MarshalIndent] lays out an array nested under indent.
func writeTests(out *bufio.Writer, tests []*TestResult, pretty bool, indent []byte) error {
	if len(tests) == 0 {
		_, _ = out.WriteString("[]")

		return nil
	}

	elementIndent := string(indent) + indentUnit
	_ = out.WriteByte('[')
	for i, test := range tests {
		if i > 0 {
			_ = out.WriteByte(',')
		}

		var data []byte
		var err error
		if pretty {
			_ = out.WriteByte('\n')
			_, _ = out.WriteString(elementIndent)
			data, err = json.MarshalIndent(test, elementIndent, indentUnit)
		} else {
			data, err = json.Marshal(test)
		}
		if err != nil {
			return err
		}
		_, _ = out.Write(data)
	}
	if pretty {
		_ = out.WriteByte('\n')
		_, _ = out.Write(indent)
	}
	_ = out.WriteByte(']')

	return nil
}
