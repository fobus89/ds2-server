package main

import (
	"fmt"
	"mmo/packet_parser/lexer"
)

func main() {

	l := lexer.NewLexer(`
	""
		"hello" 1
		"hello" 2
		"hello" 3
		"hello" 4
		"hello" 5
		"hello" 6
		"hello" 7
	`)

	for _, tok := range l.Tokens() {
		if !tok.IsEOF() {
			fmt.Println(tok)
		}
	}

}
