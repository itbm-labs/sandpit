package usage

import (
	"bytes"
	"strconv"
)

// field is one number of a usage object. The names are those of the
// Anthropic format; a format gives them a meaning in normalise.
type field uint8

const (
	fieldNone field = iota
	fieldInput
	fieldOutput
	fieldCacheRead
	fieldCacheWrite
	fieldCacheWrite1h
	fieldReasoning
	fieldToolInput
	numFields
)

// node is a place in an answer where the scanner looks for numbers.
type node uint8

const (
	nodeSkip node = iota
	// nodeRoot is the object of an answer or of one event.
	nodeRoot
	// nodeMessage is the "message" object of an Anthropic event, or the
	// "response" object of an OpenAI event or of a Code Assist answer.
	nodeMessage
	nodeUsage
	nodeInputDetails
	nodeOutputDetails
	nodeCacheCreation
	// nodeChoices is the list "choices" of a chat completion.
	nodeChoices
)

// text is a string that the scanner keeps.
type text uint8

const (
	textNone text = iota
	textModel
	textType
)

// child tells what the value of key is in the object n: an object to look
// into, a number, or a text. All formats share one table, because their
// names do not collide.
func child(n node, key string) (node, field, text) {
	switch n {
	case nodeRoot, nodeMessage:
		switch key {
		case "usage", "usageMetadata":
			return nodeUsage, 0, 0
		case "model", "modelVersion":
			return 0, 0, textModel
		}
		if n == nodeRoot {
			switch key {
			case "message", "response":
				return nodeMessage, 0, 0
			case "type":
				return 0, 0, textType
			case "choices":
				return nodeChoices, 0, 0
			}
		}
	case nodeUsage:
		switch key {
		case "input_tokens", "prompt_tokens", "promptTokenCount":
			return 0, fieldInput, 0
		case "output_tokens", "completion_tokens", "candidatesTokenCount":
			return 0, fieldOutput, 0
		case "cache_read_input_tokens", "cachedContentTokenCount":
			return 0, fieldCacheRead, 0
		case "cache_creation_input_tokens":
			return 0, fieldCacheWrite, 0
		case "thoughtsTokenCount":
			return 0, fieldReasoning, 0
		case "toolUsePromptTokenCount":
			return 0, fieldToolInput, 0
		case "input_tokens_details", "prompt_tokens_details":
			return nodeInputDetails, 0, 0
		case "output_tokens_details", "completion_tokens_details":
			return nodeOutputDetails, 0, 0
		case "cache_creation":
			return nodeCacheCreation, 0, 0
		}
	case nodeInputDetails:
		switch key {
		case "cached_tokens":
			return 0, fieldCacheRead, 0
		case "cache_write_tokens":
			return 0, fieldCacheWrite, 0
		}
	case nodeOutputDetails:
		switch key {
		case "reasoning_tokens", "thinking_tokens":
			return 0, fieldReasoning, 0
		}
	case nodeCacheCreation:
		if key == "ephemeral_1h_input_tokens" {
			return 0, fieldCacheWrite1h, 0
		}
	}
	return 0, 0, 0
}

// Limits of the scanner.
const (
	// maxToken is the longest key, number or text that the scanner keeps.
	maxToken = 128
	// maxFrames is the number of open objects that the scanner follows. The
	// deepest number is in root array, root, message, usage, details.
	maxFrames = 8
	// maxCount is the largest number of tokens that one answer can have. A
	// larger number is not a number of tokens.
	maxCount = 1 << 40
)

// states of a scanner.
type scanState uint8

const (
	scanValue scanState = iota
	scanKey
	scanColon
	scanAfter
	scanString
	scanNumber
	scanSkip
	scanSkipString
	// scanChoices is the start of the list nodeChoices.
	scanChoices
	// scanIdle ignores all bytes until the next reset: the value ended, or
	// it is not JSON.
	scanIdle
)

type frame struct {
	node  node
	array bool
}

// scanner reads one JSON value as a stream and keeps only the numbers and
// the texts of child. It keeps no other byte, so its memory does not depend
// on the length of the value.
type scanner struct {
	state  scanState
	frames [maxFrames]frame
	n      int
	skip   int // open objects and arrays in a value that is not of interest

	// The token that the scanner reads now.
	key   bool // the string is a key
	keep  bool // the token is of interest
	esc   bool // the last byte was a backslash
	over  bool // the token is too long, or has an escape that is not simple
	tok   [maxToken]byte
	tokN  int
	next  node // what the next value is
	field field
	text  text

	// The results. They stay over a reset of the value.
	nums  [numFields]int64
	have  [numFields]bool
	usage bool // the value had a number of tokens
	model string
	typ   string
	// noChoices tells that the list nodeChoices of the value is empty.
	noChoices bool
}

// reset prepares the scanner for the next value. The numbers and the model
// stay.
func (s *scanner) reset() {
	s.state, s.n, s.skip = scanValue, 0, 0
	s.next, s.field, s.text = nodeRoot, 0, 0
	s.esc, s.typ, s.usage, s.noChoices = false, "", false, false
}

// clear also forgets the numbers and the model.
func (s *scanner) clear() { *s = scanner{next: nodeRoot} }

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\r' || c == '\t' }

// write reads more bytes of the value.
func (s *scanner) write(b []byte) {
	for len(b) > 0 {
		switch s.state {
		case scanIdle:
			return
		case scanString, scanSkipString:
			b = b[s.str(b):]
			continue
		case scanSkip:
			i := bytes.IndexAny(b, `"[]{}`)
			if i < 0 {
				return
			}
			s.skipByte(b[i])
			b = b[i+1:]
			continue
		case scanNumber:
			if c := b[0]; c != ',' && c != '}' && c != ']' && !isSpace(c) {
				s.add(c)
				b = b[1:]
				continue
			}
			s.endNumber()
			s.state = scanAfter
			continue // the byte belongs to the next state
		case scanChoices:
			if c := b[0]; !isSpace(c) && c != ']' {
				s.noChoices = false
				s.state, s.skip = scanSkip, 1
				continue // the byte belongs to the next state
			}
		}
		c := b[0]
		b = b[1:]
		if isSpace(c) {
			continue
		}
		switch s.state {
		case scanValue:
			s.startValue(c)
		case scanKey:
			switch c {
			case '"':
				s.startToken(true, true)
				s.state = scanString
			case '}':
				s.pop()
			default:
				s.state = scanIdle
			}
		case scanColon:
			s.state = scanIdle
			if c == ':' {
				s.state = scanValue
			}
		case scanAfter:
			s.after(c)
		case scanChoices:
			s.noChoices = true
			s.state = scanAfter
		}
	}
}

// str reads bytes of a string, and returns how many it read.
func (s *scanner) str(b []byte) int {
	if s.esc {
		s.esc = false
		if c := b[0]; c == '/' || c == '"' || c == '\\' {
			s.add(c)
		} else {
			s.over = true
		}
		return 1
	}
	i := bytes.IndexAny(b, `"\`)
	if i < 0 {
		s.add(b...)
		return len(b)
	}
	s.add(b[:i]...)
	if b[i] == '\\' {
		s.esc = true
		return i + 1
	}
	if s.state == scanSkipString {
		s.state = scanSkip
		return i + 1
	}
	if s.key {
		s.next, s.field, s.text = nodeSkip, 0, 0
		if !s.over {
			s.next, s.field, s.text = child(s.frames[s.n-1].node, string(s.tok[:s.tokN]))
		}
		s.state = scanColon
		return i + 1
	}
	if s.keep && !s.over {
		switch s.text {
		case textModel:
			s.model = string(s.tok[:s.tokN])
		case textType:
			s.typ = string(s.tok[:s.tokN])
		}
	}
	s.state = scanAfter
	return i + 1
}

func (s *scanner) startToken(key, keep bool) {
	s.key, s.keep, s.over, s.esc, s.tokN = key, keep, false, false, 0
}

// add keeps bytes of the token.
func (s *scanner) add(b ...byte) {
	if !s.keep || s.over || s.state == scanSkipString {
		return
	}
	if s.tokN+len(b) > maxToken {
		s.over = true
		return
	}
	s.tokN += copy(s.tok[s.tokN:], b)
}

func (s *scanner) startValue(c byte) {
	switch c {
	case '{', '[':
		if s.next == nodeSkip || s.n == maxFrames {
			s.state, s.skip = scanSkip, 1
			return
		}
		if c == '[' && s.next == nodeChoices {
			s.state = scanChoices
			return
		}
		if c == '[' && s.next != nodeRoot {
			// Only the answer itself can be an array.
			s.state, s.skip = scanSkip, 1
			return
		}
		s.frames[s.n] = frame{node: s.next, array: c == '['}
		s.n++
		s.state = scanKey
		if c == '[' {
			s.state = scanValue
		}
	case ']':
		// An empty array.
		if s.n > 0 && s.frames[s.n-1].array {
			s.pop()
			return
		}
		s.state = scanIdle
	case '"':
		s.startToken(false, s.text != textNone)
		s.state = scanString
	case '}', ',', ':':
		s.state = scanIdle
	default:
		s.startToken(false, s.field != fieldNone)
		s.add(c)
		s.state = scanNumber
	}
}

func (s *scanner) endNumber() {
	if !s.keep || s.over {
		return
	}
	v, err := strconv.ParseInt(string(s.tok[:s.tokN]), 10, 64)
	if err != nil || v < 0 || v > maxCount {
		return // null, or not a number of tokens
	}
	s.nums[s.field], s.have[s.field], s.usage = v, true, true
}

func (s *scanner) after(c byte) {
	if s.n == 0 {
		s.state = scanIdle
		return
	}
	f := s.frames[s.n-1]
	switch {
	case c == ',' && f.array:
		s.state = scanValue
		s.next, s.field, s.text = f.node, 0, 0
	case c == ',':
		s.state = scanKey
	case c == '}' && !f.array, c == ']' && f.array:
		s.pop()
	default:
		s.state = scanIdle
	}
}

func (s *scanner) pop() {
	s.n--
	s.state = scanAfter
	if s.n == 0 {
		s.state = scanIdle
	}
}

func (s *scanner) skipByte(c byte) {
	switch c {
	case '"':
		s.state, s.esc = scanSkipString, false
	case '{', '[':
		s.skip++
	default:
		if s.skip--; s.skip == 0 {
			s.state = scanAfter
		}
	}
}
