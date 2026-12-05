package shell

import "testing"

func TestReadPreservesSharedInputOffset(t *testing.T) {
	workspace := syntaxWorkspace(t)
	status, out, diagnostic := runScript(t, workspace, `{ IFS= read -r first; read -r second; echo "<$first><$second>"; cat; } <<'END'
`+" first  \n"+`path\name
third
END
cat <<'END' | while IFS= read -r item; do echo "<$item>"; done
alpha

omega
END`)
	if status != 0 || out != "< first  ><path\\name>\nthird\n<alpha>\n<>\n<omega>\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
}

func TestReadSplitsFieldsAndAssignsPartialEOF(t *testing.T) {
	workspace := syntaxWorkspace(t)
	if err := workspace.WriteFile(t.Context(), "partial.txt", []byte("tail")); err != nil {
		t.Fatal(err)
	}
	status, out, diagnostic := runScript(t, workspace, `{
  IFS=: read -r a b c; echo "<$a><$b><$c>"
  read a b; echo "<$a><$b>"
  read -r; echo "<$REPLY>"
} <<'END'
a::b:c:
one\ two three\
four
`+" preserve  \n"+`END
{ read -r partial; echo "$?:<$partial>"; read -r partial; echo "$?:<$partial>"; } <partial.txt`)
	if status != 0 || out != "<a><><b:c:>\n<one two><threefour>\n< preserve  >\n1:<tail>\n1:<>\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
}

func TestLocalRestoresDynamicScopes(t *testing.T) {
	workspace := syntaxWorkspace(t)
	status, out, diagnostic := runScript(t, workspace, `value=global
inner() {
  echo "seen $value"
  local value=child
  echo "local $value"
  return 0
}
outer() {
  local value="$1"
  local value
  inner
  local uninitialized
  echo "<$value><$uninitialized>"
  echo "$(local isolated=child; echo "$value/$isolated")"
  isolated=persisted
}
uninitialized=global
outer 'one two'
echo "$value/$uninitialized/$isolated"`)
	if status != 0 || out != "seen one two\nlocal child\n<one two><>\none two/child\nglobal/global/persisted\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
}

func TestReadAndLocalCanAssignPrefixedVariables(t *testing.T) {
	workspace := syntaxWorkspace(t)
	status, out, diagnostic := runScript(t, workspace, `value=outer
f() {
  value=prefix local value=local
  echo "$value"
  value=reading read -r value
  echo "$value"
}
f <<'END'
line
END
echo "$value"`)
	if status != 0 || out != "local\nline\nouter\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
}
