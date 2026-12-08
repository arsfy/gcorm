package parser

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

// Lexer tokenizes GCO schema source code.
type Lexer struct {
	filename string
	src      []byte
	srcStr   string // single copy for zero-alloc token value slicing
	offset   int    // current byte offset
	line     int    // 1-based current line
	column   int    // 1-based current column
	errors   []string
}

// NewLexer creates a new lexer for the given source.
func NewLexer(filename string, src []byte) *Lexer {
	return &Lexer{
		filename: filename,
		src:      src,
		srcStr:   string(src),
		offset:   0,
		line:     1,
		column:   1,
	}
}

// pos returns the current source position.
func (l *Lexer) pos() ast.Position {
	return ast.Position{
		File:   l.filename,
		Offset: l.offset,
		Line:   l.line,
		Column: l.column,
	}
}

// peek returns the current rune without advancing.
func (l *Lexer) peek() (rune, int) {
	if l.offset >= len(l.src) {
		return 0, 0
	}
	if b := l.src[l.offset]; b < utf8.RuneSelf {
		return rune(b), 1
	}
	return utf8.DecodeRune(l.src[l.offset:])
}

// advance moves forward by one rune and updates position tracking.
func (l *Lexer) advance() rune {
	if l.offset >= len(l.src) {
		return 0
	}
	if b := l.src[l.offset]; b < utf8.RuneSelf {
		l.offset++
		if b == '\n' {
			l.line++
			l.column = 1
		} else {
			l.column++
		}
		return rune(b)
	}
	r, size := utf8.DecodeRune(l.src[l.offset:])
	l.offset += size
	l.column++
	return r
}

func isASCIIIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIIdentContinue(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// NextToken returns the next token from the source.
func (l *Lexer) NextToken() Token {
	if l.offset >= len(l.src) {
		return Token{Type: TokenEOF, Value: "", Pos: l.pos()}
	}

	b := l.src[l.offset]

	// Newlines
	if b == '\n' {
		pos := l.pos()
		l.offset++
		l.line++
		l.column = 1
		return Token{Type: TokenNewline, Value: "\n", Pos: pos}
	}

	// Whitespace (excluding newlines)
	if b == ' ' || b == '\t' || b == '\r' {
		return l.readWhitespace()
	}

	// Identifiers and keywords (ASCII fast path)
	if isASCIIIdentStart(b) {
		return l.readIdent()
	}

	// Comments: // and ///
	if b == '/' && l.offset+1 < len(l.src) && l.src[l.offset+1] == '/' {
		return l.readComment()
	}

	// String literals
	if b == '"' {
		return l.readString()
	}

	// Numbers, including a leading minus sign when it is immediately followed
	// by a digit.
	if (b >= '0' && b <= '9') || (b == '-' && l.offset+1 < len(l.src) && l.src[l.offset+1] >= '0' && l.src[l.offset+1] <= '9') {
		return l.readNumber()
	}

	// Non-ASCII identifier start
	if b >= utf8.RuneSelf {
		r, _ := utf8.DecodeRune(l.src[l.offset:])
		if unicode.IsLetter(r) {
			return l.readIdent()
		}
	}

	// Symbols
	return l.readSymbol()
}

// skipWhitespace advances past horizontal whitespace without allocating a Token.
func (l *Lexer) skipWhitespace() {
	src := l.src
	off := l.offset
	for off < len(src) {
		b := src[off]
		if b != ' ' && b != '\t' && b != '\r' {
			break
		}
		off++
	}
	l.column += off - l.offset
	l.offset = off
}

// readWhitespace consumes horizontal whitespace (spaces, tabs, carriage returns).
func (l *Lexer) readWhitespace() Token {
	pos := l.pos()
	start := l.offset
	l.skipWhitespace()
	return Token{Type: TokenWhitespace, Value: l.srcStr[start:l.offset], Pos: pos}
}

// readComment consumes a // or /// comment through end of line.
func (l *Lexer) readComment() Token {
	pos := l.pos()
	start := l.offset

	// Skip the first two slashes
	l.offset += 2
	l.column += 2

	// Check for doc comment (///)
	tokenType := TokenLineComment
	if l.offset < len(l.src) && l.src[l.offset] == '/' {
		l.offset++
		l.column++
		tokenType = TokenDocComment
	}

	// Consume until end of line or EOF
	src := l.src
	for l.offset < len(src) {
		b := src[l.offset]
		if b == '\n' {
			break
		}
		if b < utf8.RuneSelf {
			l.offset++
			l.column++
		} else {
			_, size := utf8.DecodeRune(src[l.offset:])
			l.offset += size
			l.column++
		}
	}

	return Token{Type: tokenType, Value: l.srcStr[start:l.offset], Pos: pos}
}

// readString consumes a double-quoted string literal with escape sequences.
func (l *Lexer) readString() Token {
	pos := l.pos()
	start := l.offset
	l.offset++ // opening quote
	l.column++

	// Fast path: scan for closing quote without escapes.
	src := l.src
	innerStart := l.offset
	asciiOnly := true
	for l.offset < len(src) {
		b := src[l.offset]
		if b == '"' {
			innerEnd := l.offset
			l.offset++
			l.column++
			rawLen := l.offset - start
			rawCols := rawLen
			if !asciiOnly {
				rawCols = utf8.RuneCount(src[start:l.offset])
			}
			return Token{
				Type:       TokenString,
				Value:      l.srcStr[innerStart:innerEnd],
				Pos:        pos,
				RawLen:     rawLen,
				RawColumns: rawCols,
			}
		}
		if b == '\n' {
			l.addError(pos, "unterminated string literal")
			rawLen := l.offset - start
			rawCols := rawLen
			if !asciiOnly {
				rawCols = utf8.RuneCount(src[start:l.offset])
			}
			return Token{
				Type:       TokenString,
				Value:      l.srcStr[innerStart:l.offset],
				Pos:        pos,
				RawLen:     rawLen,
				RawColumns: rawCols,
			}
		}
		if b == '\\' {
			break
		}
		if b < utf8.RuneSelf {
			l.offset++
			l.column++
		} else {
			asciiOnly = false
			_, size := utf8.DecodeRune(src[l.offset:])
			l.offset += size
			l.column++
		}
	}
	if l.offset >= len(src) {
		l.addError(pos, "unterminated string literal")
		rawLen := l.offset - start
		rawCols := rawLen
		if !asciiOnly {
			rawCols = utf8.RuneCount(src[start:l.offset])
		}
		return Token{
			Type:       TokenString,
			Value:      l.srcStr[innerStart:l.offset],
			Pos:        pos,
			RawLen:     rawLen,
			RawColumns: rawCols,
		}
	}

	// Slow path: string contains backslash escapes.
	var buf strings.Builder
	buf.WriteString(l.srcStr[innerStart:l.offset])
	token := func(value string) Token {
		return Token{Type: TokenString, Value: value, Pos: pos, RawLen: l.offset - start, RawColumns: utf8.RuneCount(l.src[start:l.offset])}
	}
	for {
		if l.offset >= len(l.src) {
			l.addError(pos, "unterminated string literal")
			return token(buf.String())
		}
		r, _ := l.peek()
		if r == '\n' {
			l.addError(pos, "unterminated string literal")
			return token(buf.String())
		}
		if r == '"' {
			l.advance() // closing quote
			return token(buf.String())
		}
		if r == '\\' {
			l.advance() // backslash
			if l.offset >= len(l.src) {
				l.addError(pos, "unterminated string literal")
				return token(buf.String())
			}
			escaped := l.advance()
			switch escaped {
			case 'n':
				buf.WriteByte('\n')
			case 't':
				buf.WriteByte('\t')
			case '\\':
				buf.WriteByte('\\')
			case '"':
				buf.WriteByte('"')
			default:
				l.addError(l.pos(), fmt.Sprintf("invalid escape sequence '\\%c'", escaped))
				buf.WriteRune(escaped)
			}
			continue
		}
		l.advance()
		buf.WriteRune(r)
	}
}

// readNumber consumes an integer or decimal number.
func (l *Lexer) readNumber() Token {
	pos := l.pos()
	start := l.offset
	src := l.src
	off := l.offset
	if src[off] == '-' {
		off++
	}
	for off < len(src) && src[off] >= '0' && src[off] <= '9' {
		off++
	}
	// Decimal part
	if off+1 < len(src) && src[off] == '.' && src[off+1] >= '0' && src[off+1] <= '9' {
		off++ // .
		for off < len(src) && src[off] >= '0' && src[off] <= '9' {
			off++
		}
	}
	l.column += off - l.offset
	l.offset = off
	return Token{Type: TokenNumber, Value: l.srcStr[start:off], Pos: pos}
}

// readIdent consumes an identifier and checks for boolean keywords.
func (l *Lexer) readIdent() Token {
	pos := l.pos()
	start := l.offset
	src := l.src
	off := l.offset
	for off < len(src) {
		b := src[off]
		if b < utf8.RuneSelf {
			if !isASCIIIdentContinue(b) {
				break
			}
			off++
			l.column++
		} else {
			r, size := utf8.DecodeRune(src[off:])
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
				break
			}
			off += size
			l.column++
		}
	}
	l.offset = off
	value := l.srcStr[start:off]
	switch value {
	case "true":
		return Token{Type: TokenTrue, Value: value, Pos: pos}
	case "false":
		return Token{Type: TokenFalse, Value: value, Pos: pos}
	default:
		return Token{Type: TokenIdent, Value: value, Pos: pos}
	}
}

// readSymbol consumes a single or multi-character symbol.
func (l *Lexer) readSymbol() Token {
	pos := l.pos()
	b := l.src[l.offset]
	if b < utf8.RuneSelf {
		l.offset++
		l.column++
		switch b {
		case '{':
			return Token{Type: TokenLBrace, Value: "{", Pos: pos}
		case '}':
			return Token{Type: TokenRBrace, Value: "}", Pos: pos}
		case '(':
			return Token{Type: TokenLParen, Value: "(", Pos: pos}
		case ')':
			return Token{Type: TokenRParen, Value: ")", Pos: pos}
		case '[':
			return Token{Type: TokenLBracket, Value: "[", Pos: pos}
		case ']':
			return Token{Type: TokenRBracket, Value: "]", Pos: pos}
		case '=':
			return Token{Type: TokenEquals, Value: "=", Pos: pos}
		case ',':
			return Token{Type: TokenComma, Value: ",", Pos: pos}
		case '.':
			return Token{Type: TokenDot, Value: ".", Pos: pos}
		case '?':
			return Token{Type: TokenQuestion, Value: "?", Pos: pos}
		case ':':
			return Token{Type: TokenColon, Value: ":", Pos: pos}
		case '@':
			if l.offset < len(l.src) && l.src[l.offset] == '@' {
				l.offset++
				l.column++
				return Token{Type: TokenAtAt, Value: "@@", Pos: pos}
			}
			return Token{Type: TokenAt, Value: "@", Pos: pos}
		default:
			l.addError(pos, fmt.Sprintf("unexpected character %q", rune(b)))
			return Token{Type: TokenIdent, Value: l.srcStr[pos.Offset:l.offset], Pos: pos}
		}
	}
	r := l.advance()
	l.addError(pos, fmt.Sprintf("unexpected character %q", r))
	return Token{Type: TokenIdent, Value: l.srcStr[pos.Offset:l.offset], Pos: pos}
}

// addError records a lexer error with position info.
func (l *Lexer) addError(pos ast.Position, msg string) {
	var loc string
	if pos.File != "" {
		loc = fmt.Sprintf("%s:%d:%d", pos.File, pos.Line, pos.Column)
	} else {
		loc = fmt.Sprintf("%d:%d", pos.Line, pos.Column)
	}
	l.errors = append(l.errors, fmt.Sprintf("%s: %s", loc, msg))
}

// Tokenize scans the entire source and returns all tokens.
// The returned slice always ends with a TokenEOF.
// If lexer errors were encountered, they are returned as a combined error.
func (l *Lexer) Tokenize() ([]Token, error) {
	tokens := make([]Token, 0, len(l.src)/3+8)
	for {
		tok := l.NextToken()
		tokens = append(tokens, tok)
		if tok.Type == TokenEOF {
			break
		}
	}
	if len(l.errors) > 0 {
		return tokens, fmt.Errorf("lexer errors:\n%s", strings.Join(l.errors, "\n"))
	}
	return tokens, nil
}

// tokenizeForParser scans source into dst while skipping horizontal whitespace
// tokens, which the parser ignores.
func (l *Lexer) tokenizeForParser(dst []Token) ([]Token, error) {
	tokens := dst[:0]
	for {
		if l.offset < len(l.src) {
			b := l.src[l.offset]
			if b == ' ' || b == '\t' || b == '\r' {
				l.skipWhitespace()
				continue
			}
		}
		tok := l.NextToken()
		tokens = append(tokens, tok)
		if tok.Type == TokenEOF {
			break
		}
	}
	if len(l.errors) > 0 {
		return tokens, fmt.Errorf("lexer errors:\n%s", strings.Join(l.errors, "\n"))
	}
	return tokens, nil
}
