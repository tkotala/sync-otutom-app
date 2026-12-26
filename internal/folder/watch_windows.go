package folder

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// start hlídá celý strom jedním otevřením kořene. Kdyby se otevírala každá
// podsložka, Windows by nedovolily přejmenovat složku nad ní.
func (w *watcher) start(root string) error {
	name, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	quit, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(h)
		return err
	}
	ready, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(h)
		windows.CloseHandle(quit)
		return err
	}
	w.stop = func() { windows.SetEvent(quit) }
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer windows.CloseHandle(quit)
		defer windows.CloseHandle(ready)
		defer windows.CloseHandle(h)
		buf := make([]uint32, 16<<10) // 64 KiB, zarovnané na 4 bajty
		size := uint32(len(buf) * 4)
		const what = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
			windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE
		for {
			o := &windows.Overlapped{HEvent: ready}
			windows.ResetEvent(ready)
			if err := windows.ReadDirectoryChanges(h, (*byte)(unsafe.Pointer(&buf[0])), size, true, what, nil, o, 0); err != nil {
				w.fail()
				w.f.o.Log("složka %s: hlášení změn skončilo: %v", w.f.cfg().Name, err)
				return
			}
			which, err := windows.WaitForMultipleObjects([]windows.Handle{quit, ready}, false, windows.INFINITE)
			var n uint32
			if err != nil || which == windows.WAIT_OBJECT_0 {
				windows.CancelIoEx(h, o)
				windows.GetOverlappedResult(h, o, &n, true) // paměť smí systém opustit až teď
				return
			}
			err = windows.GetOverlappedResult(h, o, &n, true)
			if errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) || err == nil && n == 0 {
				w.changed("") // změn bylo moc najednou
				continue
			}
			if err != nil {
				w.fail()
				w.f.o.Log("složka %s: hlášení změn skončilo: %v", w.f.cfg().Name, err)
				return
			}
			for off := uint32(0); off < n; {
				i := (*windows.FileNotifyInformation)(unsafe.Pointer(&buf[off/4]))
				w.changed(windows.UTF16ToString(unsafe.Slice(&i.FileName, i.FileNameLength/2)))
				if i.NextEntryOffset == 0 {
					break
				}
				off += i.NextEntryOffset
			}
		}
	}()
	return nil
}
