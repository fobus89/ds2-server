package token

import (
	"fmt"
)

type Token struct {
	Type    TokenType
	Literal string
	Line    int
	Col     int
}

func (t Token) String() string {
	return fmt.Sprintf(
		"%s{ (%d:%d) %s }",
		t.Literal,
		t.Line,
		t.Col,
		t.Type,
	)
}

func (t Token) IsEOF() bool {
	return t.Type.Is(EOF)
}

func (t Token) IsILLEGAL() bool {
	return t.Type.Is(ILLEGAL)
}

func NewEOF(line, col int) Token {
	return Token{
		Type:    EOF,
		Literal: "",
		Line:    line,
		Col:     col,
	}
}

func NewToken(t TokenType, value string) Token {
	return Token{
		Type:    t,
		Literal: value,
	}
}

func NewTokenPositioned(t TokenType, value string, line, col int) Token {
	return Token{
		Type:    t,
		Literal: value,
		Line:    line,
		Col:     col,
	}
}
