package job

import (
	"reflect"
	"testing"
)

func TestSelect(t *testing.T) {
	have := []int{0, 1, 2, 3, 4, 5, 6, 7, 8}
	for spec, want := range map[string][]int{
		"":           {1, 2, 3, 4, 5, 6, 7, 8},
		"2-4":        {2, 3, 4},
		"1, 3,3":     {1, 3},
		"~1":         {2, 3, 4, 5, 6, 7, 8},
		"~2-7":       {1, 8},
		"2-4,6,8~3":  {2, 4, 6, 8},
		"0":          {0},
		"5-2":        nil,
		"9":          nil,
		"x":          nil,
		"1,~1":       nil,
		"1-99999999": nil,
	} {
		got, err := Select("season", spec, have)
		if !reflect.DeepEqual(got, want) || (err == nil) != (want != nil) {
			t.Errorf("%q: %v %v", spec, got, err)
		}
	}
}
