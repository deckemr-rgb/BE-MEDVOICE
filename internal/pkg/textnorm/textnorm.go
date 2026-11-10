// Package textnorm menormalkan teks bahasa Indonesia untuk pencocokan bukti dan pencarian kode: huruf kecil, NFKC,
// desimal koma -> titik, tanda baca -> spasi. Dipakai validator (consult) dan terminologi agar keduanya sepakat.
package textnorm

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize: NFKC + lowercase; "1,5" -> "1.5"; karakter selain huruf/angka/_/'/'%'/'.'/'°'/'µ' menjadi spasi;
// titik yang bukan desimal menjadi spasi; spasi berulang dirapikan.
func Normalize(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	r := []rune(s)
	out := make([]rune, 0, len(r))
	for i, c := range r {
		switch {
		case c == ',' && i > 0 && i+1 < len(r) && unicode.IsDigit(r[i-1]) && unicode.IsDigit(r[i+1]):
			out = append(out, '.')
		case c == '.':
			if i > 0 && i+1 < len(r) && unicode.IsDigit(r[i-1]) && unicode.IsDigit(r[i+1]) {
				out = append(out, '.')
			} else {
				out = append(out, ' ')
			}
		case unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' || c == '/' || c == '%' || c == '°' || c == 'µ' || c == ' ':
			out = append(out, c)
		default:
			out = append(out, ' ')
		}
	}
	return strings.Join(strings.Fields(string(out)), " ")
}
