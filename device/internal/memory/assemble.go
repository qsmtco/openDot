package memory

import "github.com/wilbowes/EchoMuse/internal/turn"

// Assembler adapts Store.Assemble to turn.Assembler, which takes no arguments.
// The system prompt and the memory switch are read at the start of the turn.
type Assembler struct {
	Store *Store
	Cfg   func() (system string, memoryOn bool, n int)
}

// Assemble implements turn.Assembler.
func (a Assembler) Assemble() turn.Context {
	if a.Store == nil {
		return turn.Context{}
	}
	sys, on, n := a.Cfg()
	return a.Store.Assemble(sys, on, n)
}
