// Package repomap builds an Aider-style structural repository map ranked by
// Personalized PageRank using pure Go (zero CGO).
package repomap

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"strings"
	"unicode"
)

// Symbol represents a top-level or exported declaration extracted from a file.
type Symbol struct {
	Name      string
	Kind      string
	Line      int
	Signature string
	Exported  bool
	Receiver  string
}

// FileInfo holds the extracted structural symbols and identifier references
// for a single source file.
type FileInfo struct {
	Path     string
	Package  string
	Language string
	Symbols  []Symbol
	Refs     map[string]int
}

// IsSupportedExt reports whether the given lowercase file extension (including
// the leading dot) is supported by the extractors.
func IsSupportedExt(ext string) bool {
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs":
		return true
	default:
		return false
	}
}

// ExtractFile extracts structural symbols and identifier references from data
// based on relPath's file extension. Returns (nil, false) for unsupported files.
func ExtractFile(relPath string, data []byte) (*FileInfo, bool) {
	ext := strings.ToLower(filepath.Ext(relPath))
	switch ext {
	case ".go":
		return extractGo(relPath, data), true
	case ".ts", ".tsx", ".js", ".jsx":
		return extractJS(relPath, data, ext), true
	case ".py":
		return extractPython(relPath, data), true
	case ".rs":
		return extractRust(relPath, data), true
	default:
		return nil, false
	}
}

func extractGo(relPath string, data []byte) *FileInfo {
	info := &FileInfo{
		Path:     filepath.ToSlash(relPath),
		Language: "go",
		Refs:     make(map[string]int),
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, data, parser.SkipObjectResolution)
	if file == nil {
		// Fall back to identifier tokenization if the file could not be parsed at all.
		_ = err
		info.Refs = tokenizeIdentifiers(data, goKeywords)
		return info
	}

	if file.Name != nil {
		info.Package = file.Name.Name
	}

	// Track defined declaration identifier positions so we don't count pure
	// declarations as references to themselves.
	declPositions := make(map[token.Pos]bool)

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil {
				continue
			}
			declPositions[d.Name.Pos()] = true
			line := fset.Position(d.Pos()).Line
			sig := formatGoFuncSig(fset, d)
			kind := "func"
			recv := ""
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = "method"
				recv = formatGoExpr(fset, d.Recv.List[0].Type)
			}
			info.Symbols = append(info.Symbols, Symbol{
				Name:      d.Name.Name,
				Kind:      kind,
				Line:      line,
				Signature: sig,
				Exported:  d.Name.IsExported(),
				Receiver:  recv,
			})

		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name == nil {
						continue
					}
					declPositions[ts.Name.Pos()] = true
					line := fset.Position(ts.Pos()).Line
					kind, sig := formatGoTypeSig(fset, ts)
					info.Symbols = append(info.Symbols, Symbol{
						Name:      ts.Name.Name,
						Kind:      kind,
						Line:      line,
						Signature: sig,
						Exported:  ts.Name.IsExported(),
					})
				}
			case token.CONST, token.VAR:
				tokStr := "const"
				if d.Tok == token.VAR {
					tokStr = "var"
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, name := range vs.Names {
						if name == nil || name.Name == "_" {
							continue
						}
						declPositions[name.Pos()] = true
						if !name.IsExported() {
							continue
						}
						line := fset.Position(name.Pos()).Line
						sig := tokStr + " " + name.Name
						if vs.Type != nil {
							sig += " " + formatGoExpr(fset, vs.Type)
						}
						info.Symbols = append(info.Symbols, Symbol{
							Name:      name.Name,
							Kind:      tokStr,
							Line:      line,
							Signature: sig,
							Exported:  true,
						})
					}
				}
			}
		}
	}

	// Collect identifier references via AST walk.
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Ident:
			if node == file.Name || node.Name == "_" {
				return false
			}
			if declPositions[node.Pos()] {
				return false
			}
			if len(node.Name) < 2 || goKeywords[node.Name] {
				return false
			}
			info.Refs[node.Name]++
		}
		return true
	})

	return info
}

func formatGoExpr(fset *token.FileSet, expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, expr); err != nil {
		return ""
	}
	return collapseWhitespace(buf.String())
}

func formatGoFuncSig(fset *token.FileSet, d *ast.FuncDecl) string {
	var sb strings.Builder
	sb.WriteString("func ")
	if d.Recv != nil && len(d.Recv.List) > 0 {
		sb.WriteByte('(')
		sb.WriteString(formatGoFieldList(fset, d.Recv))
		sb.WriteString(") ")
	}
	sb.WriteString(d.Name.Name)
	if d.Type != nil {
		if d.Type.TypeParams != nil && len(d.Type.TypeParams.List) > 0 {
			sb.WriteByte('[')
			sb.WriteString(formatGoFieldList(fset, d.Type.TypeParams))
			sb.WriteByte(']')
		}
		sb.WriteByte('(')
		if d.Type.Params != nil {
			sb.WriteString(formatGoFieldList(fset, d.Type.Params))
		}
		sb.WriteByte(')')
		if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
			results := formatGoFieldList(fset, d.Type.Results)
			if len(d.Type.Results.List) == 1 && len(d.Type.Results.List[0].Names) == 0 {
				sb.WriteByte(' ')
				sb.WriteString(results)
			} else {
				sb.WriteString(" (")
				sb.WriteString(results)
				sb.WriteByte(')')
			}
		}
	}
	return collapseWhitespace(sb.String())
}

func formatGoFieldList(fset *token.FileSet, fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fl.List))
	for _, field := range fl.List {
		typeStr := formatGoExpr(fset, field.Type)
		if len(field.Names) == 0 {
			parts = append(parts, typeStr)
			continue
		}
		names := make([]string, 0, len(field.Names))
		for _, n := range field.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+typeStr)
	}
	return strings.Join(parts, ", ")
}

func formatGoTypeSig(fset *token.FileSet, ts *ast.TypeSpec) (string, string) {
	var sb strings.Builder
	sb.WriteString("type ")
	sb.WriteString(ts.Name.Name)
	if ts.TypeParams != nil && len(ts.TypeParams.List) > 0 {
		sb.WriteByte('[')
		sb.WriteString(formatGoFieldList(fset, ts.TypeParams))
		sb.WriteByte(']')
	}
	if ts.Assign.IsValid() {
		sb.WriteString(" = ")
	} else {
		sb.WriteByte(' ')
	}
	kind := "type"
	switch t := ts.Type.(type) {
	case *ast.StructType:
		kind = "struct"
		sb.WriteString("struct")
	case *ast.InterfaceType:
		kind = "interface"
		sb.WriteString("interface")
		if t.Methods != nil && len(t.Methods.List) > 0 && len(t.Methods.List) <= 4 {
			var methods []string
			for _, m := range t.Methods.List {
				if len(m.Names) > 0 {
					methods = append(methods, m.Names[0].Name)
				} else if emb := formatGoExpr(fset, m.Type); emb != "" {
					methods = append(methods, emb)
				}
			}
			if len(methods) > 0 {
				sb.WriteString(" { ")
				sb.WriteString(strings.Join(methods, "; "))
				sb.WriteString(" }")
			}
		}
	default:
		sb.WriteString(formatGoExpr(fset, ts.Type))
	}
	return kind, collapseWhitespace(sb.String())
}

func extractJS(relPath string, data []byte, ext string) *FileInfo {
	lang := "javascript"
	if ext == ".ts" || ext == ".tsx" {
		lang = "typescript"
	}
	info := &FileInfo{
		Path:     filepath.ToSlash(relPath),
		Language: lang,
		Refs:     tokenizeIdentifiers(data, jsKeywords),
	}

	lines := strings.Split(string(data), "\n")
	inBlockComment := false
	for i, raw := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(raw)
		if inBlockComment {
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				inBlockComment = false
				trimmed = strings.TrimSpace(trimmed[idx+2:])
			} else {
				continue
			}
		}
		if strings.HasPrefix(trimmed, "/*") {
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				trimmed = strings.TrimSpace(trimmed[idx+2:])
			} else {
				inBlockComment = true
				continue
			}
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}

		exported := false
		rest := trimmed
		if strings.HasPrefix(rest, "export ") {
			exported = true
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "export "))
			if strings.HasPrefix(rest, "default ") {
				rest = strings.TrimSpace(strings.TrimPrefix(rest, "default "))
			}
		}
		if strings.HasPrefix(rest, "declare ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "declare "))
		}
		if strings.HasPrefix(rest, "abstract ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "abstract "))
		}
		if strings.HasPrefix(rest, "async ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "async "))
		}

		var kind, name string
		switch {
		case strings.HasPrefix(rest, "class "):
			kind = "class"
			name = scanFirstIdent(strings.TrimPrefix(rest, "class "))
		case strings.HasPrefix(rest, "interface "):
			kind = "interface"
			name = scanFirstIdent(strings.TrimPrefix(rest, "interface "))
		case strings.HasPrefix(rest, "type "):
			kind = "type"
			name = scanFirstIdent(strings.TrimPrefix(rest, "type "))
		case strings.HasPrefix(rest, "enum "):
			kind = "enum"
			name = scanFirstIdent(strings.TrimPrefix(rest, "enum "))
		case strings.HasPrefix(rest, "function ") || strings.HasPrefix(rest, "function*"):
			kind = "function"
			after := strings.TrimPrefix(rest, "function")
			after = strings.TrimLeft(after, "* \t")
			name = scanFirstIdent(after)
		case exported && strings.HasPrefix(rest, "const "):
			kind = "const"
			name = scanFirstIdent(strings.TrimPrefix(rest, "const "))
		}

		if kind == "" || name == "" {
			continue
		}
		// Only record top-level declarations unless exported.
		if !exported && leadingIndent(raw) > 0 {
			continue
		}
		sig := cleanSigLine(trimmed)
		info.Symbols = append(info.Symbols, Symbol{
			Name:      name,
			Kind:      kind,
			Line:      lineNum,
			Signature: sig,
			Exported:  exported,
		})
	}
	return info
}

func extractPython(relPath string, data []byte) *FileInfo {
	info := &FileInfo{
		Path:     filepath.ToSlash(relPath),
		Language: "python",
		Refs:     tokenizeIdentifiers(data, pyKeywords),
	}

	lines := strings.Split(string(data), "\n")
	for i, raw := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		var kind, name string
		switch {
		case strings.HasPrefix(trimmed, "class "):
			kind = "class"
			name = scanFirstIdent(strings.TrimPrefix(trimmed, "class "))
		case strings.HasPrefix(trimmed, "async def "):
			kind = "def"
			name = scanFirstIdent(strings.TrimPrefix(trimmed, "async def "))
		case strings.HasPrefix(trimmed, "def "):
			kind = "def"
			name = scanFirstIdent(strings.TrimPrefix(trimmed, "def "))
		}
		if kind == "" || name == "" {
			continue
		}

		exported := !strings.HasPrefix(name, "_") || strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__")
		sig := strings.TrimRight(trimmed, " ")
		info.Symbols = append(info.Symbols, Symbol{
			Name:      name,
			Kind:      kind,
			Line:      lineNum,
			Signature: sig,
			Exported:  exported,
		})
	}
	return info
}

func extractRust(relPath string, data []byte) *FileInfo {
	info := &FileInfo{
		Path:     filepath.ToSlash(relPath),
		Language: "rust",
		Refs:     tokenizeIdentifiers(data, rustKeywords),
	}

	lines := strings.Split(string(data), "\n")
	inBlockComment := false
	for i, raw := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(raw)
		if inBlockComment {
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				inBlockComment = false
				trimmed = strings.TrimSpace(trimmed[idx+2:])
			} else {
				continue
			}
		}
		if strings.HasPrefix(trimmed, "/*") {
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				trimmed = strings.TrimSpace(trimmed[idx+2:])
			} else {
				inBlockComment = true
				continue
			}
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#[") {
			continue
		}

		exported := false
		rest := trimmed
		if strings.HasPrefix(rest, "pub ") {
			exported = true
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "pub "))
		} else if strings.HasPrefix(rest, "pub(") {
			if end := strings.IndexByte(rest, ')'); end > 0 {
				exported = true
				rest = strings.TrimSpace(rest[end+1:])
			}
		}
		if strings.HasPrefix(rest, "unsafe ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "unsafe "))
		}
		if strings.HasPrefix(rest, "async ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "async "))
		}
		if strings.HasPrefix(rest, "const ") && strings.Contains(rest, "fn ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "const "))
		}

		var kind, name string
		switch {
		case strings.HasPrefix(rest, "struct "):
			kind = "struct"
			name = scanFirstIdent(strings.TrimPrefix(rest, "struct "))
		case strings.HasPrefix(rest, "enum "):
			kind = "enum"
			name = scanFirstIdent(strings.TrimPrefix(rest, "enum "))
		case strings.HasPrefix(rest, "trait "):
			kind = "trait"
			name = scanFirstIdent(strings.TrimPrefix(rest, "trait "))
		case strings.HasPrefix(rest, "fn "):
			kind = "fn"
			name = scanFirstIdent(strings.TrimPrefix(rest, "fn "))
		case strings.HasPrefix(rest, "type "):
			kind = "type"
			name = scanFirstIdent(strings.TrimPrefix(rest, "type "))
		case strings.HasPrefix(rest, "impl "):
			kind = "impl"
			after := strings.TrimSpace(strings.TrimPrefix(rest, "impl "))
			if strings.HasPrefix(after, "<") {
				if end := strings.IndexByte(after, '>'); end > 0 {
					after = strings.TrimSpace(after[end+1:])
				}
			}
			// Extract the target type name ("impl Trait for Type" -> Type, else first ident).
			if idx := strings.Index(after, " for "); idx >= 0 {
				name = scanFirstIdent(strings.TrimSpace(after[idx+5:]))
			} else {
				name = scanFirstIdent(after)
			}
		}

		if kind == "" || name == "" {
			continue
		}
		if !exported && leadingIndent(raw) > 0 && kind != "fn" {
			continue
		}
		sig := cleanSigLine(trimmed)
		info.Symbols = append(info.Symbols, Symbol{
			Name:      name,
			Kind:      kind,
			Line:      lineNum,
			Signature: sig,
			Exported:  exported,
		})
	}
	return info
}

func scanFirstIdent(s string) string {
	s = strings.TrimSpace(s)
	var sb strings.Builder
	for i, r := range s {
		if i == 0 && (r == '_' || unicode.IsLetter(r)) {
			sb.WriteRune(r)
		} else if i > 0 && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			sb.WriteRune(r)
		} else {
			break
		}
	}
	return sb.String()
}

func leadingIndent(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			n++
		} else {
			break
		}
	}
	return n
}

func cleanSigLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "{")
	s = strings.TrimSuffix(s, ";")
	s = strings.TrimSpace(s)
	return collapseWhitespace(s)
}

func collapseWhitespace(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	inSpace := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			if !inSpace && sb.Len() > 0 {
				sb.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		sb.WriteByte(b)
		inSpace = false
	}
	return strings.TrimSpace(sb.String())
}

func tokenizeIdentifiers(data []byte, keywords map[string]bool) map[string]int {
	refs := make(map[string]int)
	n := len(data)
	i := 0
	for i < n {
		c := data[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			start := i
			i++
			for i < n {
				ch := data[i]
				if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
					i++
				} else {
					break
				}
			}
			if i-start >= 2 {
				ident := string(data[start:i])
				if !keywords[ident] {
					refs[ident]++
				}
			}
			continue
		}
		i++
	}
	return refs
}

var goKeywords = map[string]bool{
	"break": true, "case": true, "chan": true, "const": true, "continue": true,
	"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
	"func": true, "go": true, "goto": true, "if": true, "import": true,
	"interface": true, "map": true, "package": true, "range": true, "return": true,
	"select": true, "struct": true, "switch": true, "type": true, "var": true,
	"nil": true, "true": true, "false": true, "iota": true, "error": true,
	"string": true, "int": true, "int64": true, "int32": true, "uint": true,
	"uint64": true, "uint32": true, "byte": true, "rune": true, "bool": true,
	"float64": true, "float32": true, "any": true, "len": true, "cap": true,
	"make": true, "new": true, "append": true, "copy": true, "delete": true,
	"close": true, "panic": true, "recover": true, "print": true, "println": true,
}

var jsKeywords = map[string]bool{
	"abstract": true, "any": true, "as": true, "async": true, "await": true,
	"boolean": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "constructor": true, "continue": true, "declare": true, "default": true,
	"delete": true, "do": true, "else": true, "enum": true, "export": true,
	"extends": true, "false": true, "finally": true, "for": true, "from": true,
	"function": true, "get": true, "if": true, "implements": true, "import": true,
	"in": true, "instanceof": true, "interface": true, "let": true, "module": true,
	"new": true, "null": true, "number": true, "object": true, "of": true,
	"private": true, "protected": true, "public": true, "readonly": true, "return": true,
	"set": true, "static": true, "string": true, "super": true, "switch": true,
	"this": true, "throw": true, "true": true, "try": true, "type": true,
	"typeof": true, "undefined": true, "unknown": true, "var": true, "void": true,
	"while": true, "with": true, "yield": true,
}

var pyKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true,
	"assert": true, "async": true, "await": true, "break": true, "class": true,
	"continue": true, "def": true, "del": true, "elif": true, "else": true,
	"except": true, "finally": true, "for": true, "from": true, "global": true,
	"if": true, "import": true, "in": true, "is": true, "lambda": true,
	"nonlocal": true, "not": true, "or": true, "pass": true, "raise": true,
	"return": true, "self": true, "cls": true, "try": true, "while": true,
	"with": true, "yield": true, "str": true, "int": true, "float": true,
	"bool": true, "list": true, "dict": true, "set": true, "tuple": true,
	"len": true, "range": true, "print": true,
}

var rustKeywords = map[string]bool{
	"as": true, "async": true, "await": true, "break": true, "const": true,
	"continue": true, "crate": true, "dyn": true, "else": true, "enum": true,
	"extern": true, "false": true, "fn": true, "for": true, "if": true,
	"impl": true, "in": true, "let": true, "loop": true, "match": true,
	"mod": true, "move": true, "mut": true, "pub": true, "ref": true,
	"return": true, "self": true, "Self": true, "static": true, "struct": true,
	"super": true, "trait": true, "true": true, "type": true, "unsafe": true,
	"use": true, "where": true, "while": true, "Some": true, "None": true,
	"Ok": true, "Err": true, "Result": true, "Option": true, "String": true,
	"Vec": true, "Box": true, "str": true, "bool": true, "usize": true,
	"isize": true, "i32": true, "i64": true, "u32": true, "u64": true,
	"f32": true, "f64": true,
}
