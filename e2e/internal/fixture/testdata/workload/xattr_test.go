package main
import("os";"path/filepath";"strings";"testing")
func TestMissingXattrReportsError(t *testing.T) {
 path:=filepath.Join(t.TempDir(), "owned")
 if err:=os.WriteFile(path, nil, 0600); err!=nil {t.Fatal(err)}
 err:=checkImageXattr(path,"user.bytes","610062")
 if err==nil || !strings.Contains(err.Error(),"user.bytes") {t.Fatalf("missing xattr: %v",err)}
}
