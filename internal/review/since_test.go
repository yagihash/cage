package review

import (
	"fmt"
	"reflect"
	"testing"
)

func TestSinceOf(t *testing.T) {
	was := map[string]string{"same": "1", "other": "1", "gone": "1", "binary": ""}
	is := map[string]string{"same": "1", "other": "2", "new": "1", "binary": ""}
	want := &Since{Changed: []string{"binary", "new", "other"}, Gone: []string{"gone"}}
	if got := SinceOf(was, is); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := SinceOf(was, was); got == nil || len(got.Changed) != 1 {
		t.Errorf("only the binary file is read again: %+v", got)
	}
	many := map[string]string{}
	for i := range maxSince {
		many[fmt.Sprint(i)] = "1"
	}
	if got := SinceOf(nil, many); got == nil {
		t.Error("as many as may be are not named")
	}
	many["one more"] = "1"
	if got := SinceOf(nil, many); got != nil {
		t.Errorf("%d files are named", len(got.Changed))
	}
}
