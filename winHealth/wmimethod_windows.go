//go:build windows

package winHealth

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// wmiInstance is the first instance of a WMI class, for calling its methods.
// The wmi package runs queries but returns only the ReturnValue of a method,
// while the RDS licensing methods return their results in out-parameters.
type wmiInstance struct {
	obj *ole.IDispatch
}

// withWMIInstance connects to namespace on this host and runs fn with the
// first instance of class, all on one COM-initialized OS thread.
func withWMIInstance(namespace, class string, fn func(inst wmiInstance) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		var oleErr *ole.OleError
		// S_FALSE (1): COM was already initialized on this thread.
		if !errors.As(err, &oleErr) || (oleErr.Code() != ole.S_OK && oleErr.Code() != 1) {
			return fmt.Errorf("CoInitializeEx: %w", err)
		}
	}
	defer ole.CoUninitialize()

	unknown, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
	if err != nil {
		return fmt.Errorf("create SWbemLocator: %w", err)
	}
	defer unknown.Release()
	locator, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return fmt.Errorf("SWbemLocator: %w", err)
	}
	defer locator.Release()

	serviceV, err := oleutil.CallMethod(locator, "ConnectServer", nil, namespace)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", namespace, err)
	}
	defer serviceV.Clear()

	setV, err := oleutil.CallMethod(serviceV.ToIDispatch(), "InstancesOf", class)
	if err != nil {
		return fmt.Errorf("list %s: %w", class, err)
	}
	defer setV.Clear()
	set := setV.ToIDispatch()

	countV, err := oleutil.GetProperty(set, "Count")
	if err != nil {
		return fmt.Errorf("count %s: %w", class, err)
	}
	count, _ := variantUint(countV)
	countV.Clear()
	if count == 0 {
		return fmt.Errorf("no %s instance", class)
	}

	itemV, err := oleutil.CallMethod(set, "ItemIndex", 0)
	if err != nil {
		return fmt.Errorf("get %s: %w", class, err)
	}
	defer itemV.Clear()
	return fn(wmiInstance{obj: itemV.ToIDispatch()})
}

// wmiOutParams is the result of a WMI method call.
type wmiOutParams struct {
	obj *ole.IDispatch
}

// call runs method with the named in-parameters. It fails when the method
// does not return 0.
func (i wmiInstance) call(method string, in map[string]any) (out wmiOutParams, release func(), err error) {
	args := []any{method}
	if len(in) > 0 {
		inV, err := i.inParams(method, in)
		if err != nil {
			return wmiOutParams{}, nil, err
		}
		defer inV.Clear()
		args = append(args, inV.ToIDispatch())
	}

	outV, err := oleutil.CallMethod(i.obj, "ExecMethod_", args...)
	if err != nil {
		return wmiOutParams{}, nil, fmt.Errorf("%s: %w", method, err)
	}
	out = wmiOutParams{obj: outV.ToIDispatch()}
	release = func() { outV.Clear() }

	if rv, ok := out.uint("ReturnValue"); ok && rv != 0 {
		release()
		return wmiOutParams{}, nil, fmt.Errorf("%s returned %d", method, rv)
	}
	return out, release, nil
}

// inParams makes the in-parameters object of method.
func (i wmiInstance) inParams(method string, in map[string]any) (*ole.VARIANT, error) {
	methodsV, err := oleutil.GetProperty(i.obj, "Methods_")
	if err != nil {
		return nil, fmt.Errorf("%s: methods: %w", method, err)
	}
	defer methodsV.Clear()
	methodV, err := oleutil.CallMethod(methodsV.ToIDispatch(), "Item", method)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	defer methodV.Clear()
	defV, err := oleutil.GetProperty(methodV.ToIDispatch(), "InParameters")
	if err != nil {
		return nil, fmt.Errorf("%s: in-parameters: %w", method, err)
	}
	defer defV.Clear()
	inV, err := oleutil.CallMethod(defV.ToIDispatch(), "SpawnInstance_")
	if err != nil {
		return nil, fmt.Errorf("%s: in-parameters: %w", method, err)
	}

	propsV, err := oleutil.GetProperty(inV.ToIDispatch(), "Properties_")
	if err != nil {
		inV.Clear()
		return nil, fmt.Errorf("%s: in-parameters: %w", method, err)
	}
	defer propsV.Clear()
	for name, value := range in {
		propV, err := oleutil.CallMethod(propsV.ToIDispatch(), "Item", name)
		if err != nil {
			inV.Clear()
			return nil, fmt.Errorf("%s: parameter %s: %w", method, name, err)
		}
		_, err = oleutil.PutProperty(propV.ToIDispatch(), "Value", value)
		propV.Clear()
		if err != nil {
			inV.Clear()
			return nil, fmt.Errorf("%s: parameter %s: %w", method, name, err)
		}
	}
	return inV, nil
}

func (o wmiOutParams) uint(name string) (uint32, bool) {
	v, err := oleutil.GetProperty(o.obj, name)
	if err != nil {
		return 0, false
	}
	defer v.Clear()
	return variantUint(v)
}

func (o wmiOutParams) strings(name string) []string {
	v, err := oleutil.GetProperty(o.obj, name)
	if err != nil {
		return nil
	}
	defer v.Clear()
	if v.VT&ole.VT_ARRAY == 0 {
		if s, ok := v.Value().(string); ok && s != "" {
			return []string{s}
		}
		return nil
	}
	// WMI hands string arrays over as arrays of VARIANTs, which
	// ToStringArray would read as BSTRs and crash on; ToValueArray reads
	// each element by its type.
	var out []string
	for _, e := range v.ToArray().ToValueArray() {
		if s, ok := e.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// variantUint reads a WMI integer. WMI hands uint32 values over as VT_I4, so
// values past 2^31 arrive negative and are turned back.
func variantUint(v *ole.VARIANT) (uint32, bool) {
	switch x := v.Value().(type) {
	case int8:
		return uint32(uint8(x)), true
	case int16:
		return uint32(uint16(x)), true
	case int32:
		return uint32(x), true
	case int64:
		return uint32(x), true
	case int:
		return uint32(x), true
	case uint8:
		return uint32(x), true
	case uint16:
		return uint32(x), true
	case uint32:
		return x, true
	case uint64:
		return uint32(x), true
	case uint:
		return uint32(x), true
	}
	return 0, false
}
