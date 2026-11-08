package bridge

import (
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"sync"
)

// Rows are read into structs by column name (the `db` tag), so SELECT * keeps
// working when a later version adds columns: unknown columns are skipped and
// NULL becomes the zero value.

var fieldCache sync.Map // reflect.Type -> map[string]int

func fieldsOf(t reflect.Type) map[string]int {
	if m, ok := fieldCache.Load(t); ok {
		return m.(map[string]int)
	}
	m := map[string]int{}
	for i := 0; i < t.NumField(); i++ {
		if tag := t.Field(i).Tag.Get("db"); tag != "" && tag != "-" {
			m[tag] = i
		}
	}
	fieldCache.Store(t, m)
	return m
}

type cell struct{ f reflect.Value }

func (c cell) Scan(src any) error {
	switch c.f.Kind() {
	case reflect.String:
		switch v := src.(type) {
		case nil:
			c.f.SetString("")
		case string:
			c.f.SetString(v)
		case []byte:
			c.f.SetString(string(v))
		case int64:
			c.f.SetString(strconv.FormatInt(v, 10))
		case float64:
			c.f.SetString(strconv.FormatFloat(v, 'f', -1, 64))
		default:
			c.f.SetString(fmt.Sprint(v))
		}
	case reflect.Int, reflect.Int64:
		switch v := src.(type) {
		case nil:
			c.f.SetInt(0)
		case int64:
			c.f.SetInt(v)
		case float64:
			c.f.SetInt(int64(v))
		case bool:
			if v {
				c.f.SetInt(1)
			} else {
				c.f.SetInt(0)
			}
		case string:
			n, _ := strconv.ParseInt(v, 10, 64)
			c.f.SetInt(n)
		case []byte:
			n, _ := strconv.ParseInt(string(v), 10, 64)
			c.f.SetInt(n)
		}
	default:
		return fmt.Errorf("claude-bridge: cannot read a column into a %s", c.f.Kind())
	}
	return nil
}

func scanAll[T any](rows *sql.Rows) ([]T, error) {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var zero T
	idx := fieldsOf(reflect.TypeOf(zero))
	var out []T
	for rows.Next() {
		var item T
		v := reflect.ValueOf(&item).Elem()
		dest := make([]any, len(cols))
		for i, c := range cols {
			if fi, ok := idx[c]; ok {
				dest[i] = cell{v.Field(fi)}
			} else {
				dest[i] = new(any)
			}
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func queryAll[T any](s *Store, q string, args ...any) ([]T, error) {
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	return scanAll[T](rows)
}

func queryOne[T any](s *Store, q string, args ...any) (*T, error) {
	list, err := queryAll[T](s, q, args...)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}
