package configapply

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/extracfg"
)

// ParseExtraFile is the ParseExtra hostd uses: an ExtraEditor over
// internal/extracfg.
func ParseExtraFile(data []byte) (ExtraEditor, error) {
	f, err := extracfg.Parse(data)
	if err != nil {
		return nil, err
	}
	return extraFileEditor{f}, nil
}

type extraFileEditor struct{ f *extracfg.File }

func (e extraFileEditor) Bytes() []byte { return e.f.Bytes() }

func (e extraFileEditor) GetBool(path string) (value, ok bool) {
	v, err := e.f.Get(path)
	if err != nil {
		return false, false
	}
	return v.AsBool()
}

func (e extraFileEditor) GetInt(path string) (value int, ok bool) {
	v, err := e.f.Get(path)
	if err != nil {
		return 0, false
	}
	return v.AsInt()
}

func (e extraFileEditor) SetBool(path string, v bool) error { return e.f.Set(path, extracfg.Bool(v)) }
func (e extraFileEditor) SetInt(path string, v int) error   { return e.f.Set(path, extracfg.Int(v)) }
func (e extraFileEditor) SetFloat(path string, v float64) error {
	return e.f.Set(path, extracfg.Float(v))
}
func (e extraFileEditor) SetString(path, v string) error {
	return e.f.Set(path, extracfg.String(v))
}

func (e extraFileEditor) Plugins() []string {
	list, _ := e.f.GetList("EnablePlugins")
	return list
}

func (e extraFileEditor) SetPlugins(names []string) error {
	return e.f.SetList("EnablePlugins", names)
}

func (e extraFileEditor) PluginScalar(tag, key string) (string, bool) {
	v, err := e.f.Doc(tag).Get(key)
	if err != nil {
		return "", false
	}
	if b, ok := v.AsBool(); ok {
		return strconv.FormatBool(b), true
	}
	if n, ok := v.AsInt(); ok {
		return strconv.Itoa(n), true
	}
	if x, ok := v.AsFloat(); ok {
		return strconv.FormatFloat(x, 'f', -1, 64), true
	}
	return v.AsString()
}

// pluginValue converts a Go scalar to the extracfg value that writes it.
func pluginValue(v any) (extracfg.Value, error) {
	switch x := v.(type) {
	case bool:
		return extracfg.Bool(x), nil
	case int:
		return extracfg.Int(x), nil
	case float64:
		return extracfg.Float(x), nil
	case string:
		return extracfg.String(x), nil
	}
	return extracfg.Value{}, fmt.Errorf("unsupported plugin value %T", v)
}

// SetPluginScalar writes a bool, int or string. A plugin document that does
// not exist yet is created with that one key.
func (e extraFileEditor) SetPluginScalar(tag, key string, v any) error {
	val, err := pluginValue(v)
	if err != nil {
		return err
	}
	if _, err := e.f.PluginDoc(tag); err != nil {
		if !errors.Is(err, extracfg.ErrNotFound) {
			return err
		}
		// Doc.Set cannot create a document: start it with its tag line.
		if err := e.f.SetPluginDoc(tag, tag+"\n"); err != nil {
			return err
		}
	}
	return e.f.Doc(tag).Set(key, val)
}
