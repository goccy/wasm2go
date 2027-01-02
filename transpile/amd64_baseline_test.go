package transpile_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// levelBodyRe matches the symbols of the bodies that a dispatch stub
// reaches only on a CPU with their features.
var levelBodyRe = regexp.MustCompile(`^[Ff]n\d+(?:l\d+)?(avx|avx2)$`)

// pastAVXRe matches an instruction that needs more than AVX: the 256-bit
// integer ones and the lane moves of AVX2 (the splices use no 256-bit float
// instruction, so any Y register), and FMA and F16C.
var pastAVXRe = regexp.MustCompile(`\bY\d+\b|^\s*(?:VFN?M(?:ADD|SUB)|VCVTPH2PS|VCVTPS2PH|VPBROADCAST|VEXTRACTI128|VINSERTI128|VPERMQ|VZEROUPPER|VPS[LR][LA]V|VPBLENDD|VPMASKMOV|LZCNT|TZCNT|ANDN[LQ]|BLS|SARX|SHLX|SHRX|PDEP|PEXT[LQ]|MULX|RORX)`)

// pastSSE2Re matches the mnemonics of instructions that not every amd64 CPU
// has: SSE3 to SSE4.2, POPCNT, and the VEX encodings (AVX, AVX2, FMA, F16C).
var pastSSE2Re = regexp.MustCompile(`^(?:V[A-Z].*|POPCNT[LQW]|PSHUFB|PALIGNR|PABS[BWD]|PSIGN[BWD]|PH(?:ADD|SUB).*|PMADDUBSW|PMULHRSW|` +
	`HADDP[SD]|HSUBP[SD]|ADDSUBP[SD]|MOVDDUP|MOVS[HL]DUP|LDDQU|` +
	`PINSR[BDQ]|PEXTR[BDQ]|PMOV[SZ]X.*|PBLEND.*|BLEND.*|ROUND[SP][SD]|PTEST|PMULLD|PMULDQ|PCMPEQQ|PCMPGTQ|` +
	`PMINS[BD]|PMINU[WD]|PMAXS[BD]|PMAXU[WD]|PACKUSDW|INSERTPS|EXTRACTPS|DPP[SD]|MPSADBW|PHMINPOSUW|CRC32.*)$`)

// gcFeatureTest returns the runtime variable gc reads before it uses op,
// as the assembly spells it once its macros are expanded. gc itself
// writes population counts, roundings and fused multiply-adds only.
func gcFeatureTest(op string) string {
	switch {
	case strings.HasPrefix(op, "POPCNT"):
		return "runtime·x86HasPOPCNT"
	case strings.HasPrefix(op, "ROUND"):
		return "runtime·x86HasSSE41"
	}
	return "runtime·x86HasFMA"
}

// requireAmd64Baseline: the amd64 assembly is built at every GOAMD64, so
// what a CPU without AVX runs of it (every body but those a dispatch stub
// tests for) holds no instruction such a CPU may lack, unless gc wrote it
// behind a test of its own. files are those of a translation.
func requireAmd64Baseline(t *testing.T, files map[string][]byte) {
	t.Helper()
	for file, data := range files {
		// The body of amd64.s is in the file it includes, with what its
		// instructions repeat behind macros.
		if filepath.Base(file) != "amd64.h" {
			continue
		}
		asm, _ := testfixture.ExpandAsmMacros(string(data))
		for _, body := range strings.Split(asm, "\nTEXT ·")[1:] {
			sym := body[:strings.Index(body, "(SB)")]
			level := ""
			if m := levelBodyRe.FindStringSubmatch(sym); m != nil {
				level = m[1]
			}
			for _, ins := range strings.FieldsFunc(body, func(r rune) bool { return r == '\n' || r == ';' }) {
				if level == "avx" && pastAVXRe.MatchString(ins) && !strings.Contains(body, gcFeatureTest("VFMADD")+"(SB)") {
					t.Errorf("%s: %s holds %q, which AVX does not promise", file, sym, strings.TrimSpace(ins))
				}
				if level != "" {
					continue
				}
				op, _, _ := strings.Cut(strings.TrimSpace(ins), " ")
				op, _, _ = strings.Cut(op, "\t")
				if pastSSE2Re.MatchString(op) && !strings.Contains(body, gcFeatureTest(op)+"(SB)") {
					t.Errorf("%s: %s holds %q, untested", file, sym, strings.TrimSpace(ins))
				}
			}
		}
	}
}
