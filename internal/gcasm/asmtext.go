package gcasm

import (
	"sort"
	"strings"
	"text/scanner"
	"unicode"
	"unicode/utf8"
)

// asmText is the instructions of an assembly file, one after the other, as
// the tokens that the assembler's lexer splits them into. It names by macros
// what they repeat: a token, or some that follow each other in an
// instruction, up to all of it.
//
// The preprocessor replaces tokens, not text, before the assembler parses an
// instruction. A macro can so stand for any run of tokens, also for a part of
// an operand, and the machine code is that of the spelled-out instructions.
type asmText struct {
	syms   []asmSymbol
	tokens map[string]int32 // the symbol of each token
	seq    []int32          // the symbols of the instructions, each ended by asmEnd
	lexer  scanner.Scanner
}

// asmSymbol is a token, or a pair: two symbols next to each other.
type asmSymbol struct {
	text        string
	a, b        int32 // what a pair is of
	first, last bool  // whether text starts with an identifier's character, and ends with what one continues
}

// asmEnd is the symbol that ends an instruction. No pair is of it, so that the
// zero asmSymbol.b tells a token.
const asmEnd = 0

// asmMacroNameLen is the length of the names that most macros of a large file
// have (see asmMacroName).
const asmMacroNameLen = 2

func newAsmText() *asmText {
	return &asmText{syms: make([]asmSymbol, 1), tokens: map[string]int32{}}
}

// lex starts the lexer on src. It reads the tokens that the assembler's does
// (cmd/asm/internal/lex), but for those add makes of two.
func (t *asmText) lex(src string) {
	t.lexer.Init(strings.NewReader(src))
	t.lexer.Mode = scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanChars | scanner.ScanStrings |
		scanner.ScanComments | scanner.SkipComments
	t.lexer.IsIdentRune = func(r rune, i int) bool { return isAsmIdentRune(r) && (i > 0 || !unicode.IsDigit(r)) }
	// The assembler reports what its lexer refuses; without this, the scanner
	// writes to standard error.
	t.lexer.Error = func(*scanner.Scanner, string) {}
}

// add appends an instruction or a label. Of its blanks, only those stay that the
// lexer needs.
func (t *asmText) add(instr string) {
	t.lex(instr)
	end := 0           // of the token before
	afterBlank := true // whether a blank after that token is for the eye only
	for tok := t.lexer.Scan(); tok != scanner.EOF; tok = t.lexer.Scan() {
		text := t.lexer.TokenText()
		// The tokens that the assembler makes of two characters.
		switch two := text + string(t.lexer.Peek()); two {
		case "<<", ">>", "->", "@>":
			t.lexer.Next()
			text = two
		}
		r, _ := utf8.DecodeRuneInString(text)
		// pair and writeNext put the blank before an identifier or a number that
		// would continue the token before.
		if t.lexer.Offset > end && !afterBlank && (!isAsmIdentRune(r) || !t.syms[t.seq[len(t.seq)-1]].last) {
			t.token(text) // so that no macro has this name
			text = " " + text
		}
		end = t.lexer.Pos().Offset
		// Nothing makes one token with a comma before it, and only a character
		// of an identifier makes one with an identifier before it.
		afterBlank = tok == scanner.Ident || tok == ','
		t.seq = append(t.seq, t.token(text))
	}
	t.seq = append(t.seq, asmEnd)
}

// reserve keeps nameRepeats from giving a macro a name that is an identifier of
// text, a part of the file that is not added.
func (t *asmText) reserve(text string) {
	t.lex(text)
	for tok := t.lexer.Scan(); tok != scanner.EOF; tok = t.lexer.Scan() {
		t.token(t.lexer.TokenText())
	}
}

// token returns the symbol of a token.
func (t *asmText) token(text string) int32 {
	id, ok := t.tokens[text]
	if !ok {
		first, _ := utf8.DecodeRuneInString(text)
		last, _ := utf8.DecodeLastRuneInString(text)
		id = int32(len(t.syms))
		t.tokens[text] = id
		// The lexer reads an E after the number "1." as the start of its exponent.
		number := last == '.' && len(text) > 1
		t.syms = append(t.syms, asmSymbol{text: text, first: isAsmIdentRune(first), last: isAsmIdentRune(last) || number})
	}
	return id
}

// pair returns the two symbols a and b as one.
func (t *asmText) pair(a, b int32) asmSymbol {
	x, y := t.syms[a], t.syms[b]
	blank := ""
	if x.last && y.first {
		blank = " "
	}
	return asmSymbol{text: x.text + blank + y.text, a: a, b: b, first: x.first, last: y.last}
}

// pairRepeats makes pairs of the symbols that stand next to each other more than
// once, until there are none. A pair can be of pairs, so that longer and longer
// runs of tokens become one symbol, up to whole instructions.
func (t *asmText) pairRepeats() {
	type symbols [2]int32
	type candidate struct {
		symbols
		saves int // what a macro for the pair would, were there no others
	}
	for {
		count := map[symbols]int{}
		for i := 1; i < len(t.seq); i++ {
			if t.seq[i-1] != asmEnd && t.seq[i] != asmEnd {
				count[symbols{t.seq[i-1], t.seq[i]}]++
			}
		}
		var found []candidate
		for s, n := range count {
			if n > 1 {
				size := len(t.syms[s[0]].text) + len(t.syms[s[1]].text)
				found = append(found, candidate{s, macroSaves(n, size, asmMacroNameLen, size)})
			}
		}
		sort.Slice(found, func(i, j int) bool {
			a, b := found[i], found[j]
			if a.saves != b.saves {
				return a.saves > b.saves
			}
			return a.symbols[0] < b.symbols[0] || a.symbols[0] == b.symbols[0] && a.symbols[1] < b.symbols[1]
		})
		// Two pairs that can overlap are not made at once: the one that saves
		// less is counted again without what the other one took.
		pairs := map[symbols]int32{}
		starts, ends := map[int32]bool{}, map[int32]bool{}
		for _, c := range found {
			a, b := c.symbols[0], c.symbols[1]
			if a == b || starts[b] || ends[a] {
				continue
			}
			starts[a], ends[b] = true, true
			pairs[c.symbols] = int32(len(t.syms))
			t.syms = append(t.syms, t.pair(a, b))
		}
		if len(pairs) == 0 {
			return
		}
		seq := t.seq[:0]
		for i := 0; i < len(t.seq); i++ {
			id := t.seq[i]
			if i+1 < len(t.seq) {
				if pair, ok := pairs[symbols{id, t.seq[i+1]}]; ok {
					id = pair
					i++
				}
			}
			seq = append(seq, id)
		}
		t.seq = seq
	}
}

// choose returns which symbols to name by macros: how often the instructions have
// each name, 0 for a symbol without one, and by how many bytes the file is shorter
// for them, but for the blanks beside the names. length holds the length of what
// each symbol is written as without a macro for a pair that it is part of.
//
// The macros' bodies have none of each other's names: a body of macros is
// shorter, but the assembler takes longer to expand it. So a name only
// counts where the instructions have it, and a pair that they have too seldom is
// its parts there.
func (t *asmText) choose(length []int) (refs []int, saves int) {
	refs = make([]int, len(t.syms))
	for _, id := range t.seq {
		refs[id]++
	}
	// A pair comes after its parts in syms.
	for id := len(t.syms) - 1; id >= 0; id-- {
		s := t.syms[id]
		without := len(s.text)
		if s.b != 0 {
			without = length[s.a] + length[s.b]
		}
		if macroSaves(refs[id], without, asmMacroNameLen, len(s.text)) > 0 {
			saves += macroSaves(refs[id], len(s.text), asmMacroNameLen, len(s.text))
			continue
		}
		if s.b != 0 {
			refs[s.a] += refs[id]
			refs[s.b] += refs[id]
		}
		refs[id] = 0
	}
	return refs, saves
}

// nameRepeats adds macros to macros that together make the file shorter, and puts
// their names into the instructions, the shortest for what these have most. It is an
// estimate that each of them pays: a name can need a blank where what it stands for
// does not, and the names of the other macros have not all the same length.
//
// The preprocessor replaces a macro's name wherever the file has it as an
// identifier, in the body of another macro too. So no name is one of the tokens:
// those of the instructions, and those of the rest of the file (see reserve). A
// macro then stands nowhere but where it is put here, whatever the file holds.
//
// The macros of the headers the file includes are not in its text. Were a name one
// of them, or an identifier of the body of one, the assembler would refuse the
// file ("redefinition of macro"), or replace it there. Those of go_asm.h have a
// "_" in their names. Those of textflag.h and funcdata.h, and the identifiers in
// them other than the SB of every TEXT line, are longer than any name that the
// macros of a file can reach.
func (t *asmText) nameRepeats(macros asmMacros) {
	t.pairRepeats()
	// What a macro saves depends on what stands in its place without it, and so
	// on the other macros. Each choice takes those of the choice before into
	// account, the first one none, as long as it saves more.
	length := make([]int, len(t.syms))
	refs, saves := make([]int, len(t.syms)), 0
	for {
		for id, s := range t.syms {
			switch {
			case refs[id] > 0:
				length[id] = asmMacroNameLen
			case s.b != 0:
				length[id] = length[s.a] + length[s.b]
			default:
				length[id] = len(s.text)
			}
		}
		r, s := t.choose(length)
		if s <= saves {
			break
		}
		refs, saves = r, s
	}
	var named []int
	for id, n := range refs {
		if n > 0 {
			named = append(named, id)
		}
	}
	sort.SliceStable(named, func(i, j int) bool { return refs[named[i]] > refs[named[j]] })
	n := 0
	for _, id := range named {
		name := asmMacroName(n)
		for t.tokens[name] != 0 {
			n++
			name = asmMacroName(n)
		}
		text := strings.TrimPrefix(t.syms[id].text, " ")
		if !macroPays(refs[id], name, text) {
			continue // the name is longer than asmMacroNameLen
		}
		n++
		macros[name] = text
		t.syms[id] = asmSymbol{text: name, first: true, last: true}
	}
}

// writeNext writes the next of the instructions to b, in the order they were added
// in.
func (t *asmText) writeNext(b *strings.Builder) {
	last := false // that of the symbol before
	var write func(id int32)
	write = func(id int32) {
		s := t.syms[id]
		if s.b != 0 {
			write(s.a)
			write(s.b)
			return
		}
		if last && s.first {
			b.WriteByte(' ')
		}
		b.WriteString(s.text)
		last = s.last
	}
	for t.seq[0] != asmEnd {
		write(t.seq[0])
		t.seq = t.seq[1:]
	}
	t.seq = t.seq[1:]
}

const (
	asmLetters  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	asmAlphanum = asmLetters + "0123456789"
)

// asmMacroName returns the n-th name that a macro of an asmText can have, the
// shortest first: a letter, then letters and digits (A, ..., z, AA, ...).
func asmMacroName(n int) string {
	// tail is the number of characters after the first one; span the number of
	// names of that length.
	tail, span := 0, len(asmLetters)
	for n >= span {
		n -= span
		tail++
		span *= len(asmAlphanum)
	}
	name := make([]byte, 1+tail)
	for i := tail; i > 0; i-- {
		name[i] = asmAlphanum[n%len(asmAlphanum)]
		n /= len(asmAlphanum)
	}
	name[0] = asmLetters[n]
	return string(name)
}
