// Command api prints a reviewable baseline from the compiler's export data.
// Run from the repository root. Includes importable fixtures but excludes internal packages and commands.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"log"
	"os"
	"os/exec"
	"sort"
	"strings"
)

func main() {
	for _, module := range []string{".", "xray", "singbox"} {
		if err := scan(module); err != nil {
			log.Fatal(err)
		}
	}
}

func scan(dir string) error {
	cmd := exec.Command("go", "list", "-mod=readonly", "-export", "-deps", "-json=Name,ImportPath,Export,DepOnly", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	archives := map[string]string{}
	var paths []string
	for dec.More() {
		var p struct {
			Name, ImportPath, Export string
			DepOnly                  bool
		}
		if err := dec.Decode(&p); err != nil {
			return err
		}
		archives[p.ImportPath] = p.Export
		if !p.DepOnly && p.Name != "main" && !strings.Contains(p.ImportPath+"/", "/internal/") {
			paths = append(paths, p.ImportPath)
		}
	}
	if len(paths) == 0 {
		return fmt.Errorf("%s: no public packages", dir)
	}
	sort.Strings(paths)
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(archives[path])
	})
	for _, path := range paths {
		p, err := imp.Import(path)
		if err != nil {
			return err
		}
		fmt.Printf("\npackage %s %s\n", path, p.Name())
		for _, name := range p.Scope().Names() {
			obj := p.Scope().Lookup(name)
			if !obj.Exported() {
				continue
			}
			q := types.RelativeTo(p)
			switch v := obj.(type) {
			case *types.Const:
				fmt.Println(types.ObjectString(v, q), "=", v.Val().ExactString())
			case *types.TypeName:
				if v.IsAlias() {
					fmt.Println(types.ObjectString(v, q))
					continue
				}
				t := v.Type().(*types.Named)
				// Hide private storage, but retain embedding and comparability,
				// both of which may affect existing callers.
				if st, ok := t.Underlying().(*types.Struct); ok {
					fmt.Printf("type %s struct (comparable=%t)\n", name, types.Comparable(t))
					for i := range st.NumFields() {
						f := st.Field(i)
						if !f.Exported() && !f.Embedded() {
							continue
						}
						field := f.Name()
						if f.Embedded() {
							field = "(embedded)"
						}
						fmt.Printf("  %s %s", field, types.TypeString(f.Type(), q))
						if tag := st.Tag(i); tag != "" {
							fmt.Printf(" %q", tag)
						}
						fmt.Println()
					}
				} else {
					fmt.Println("type", name, types.TypeString(t.Underlying(), q))
				}
				var methods []string
				for m := range t.Methods() {
					if m.Exported() {
						methods = append(methods, types.ObjectString(m, q))
					}
				}
				sort.Strings(methods)
				for _, m := range methods {
					fmt.Println(m)
				}
			default:
				fmt.Println(types.ObjectString(v, q))
			}
		}
	}
	return nil
}
