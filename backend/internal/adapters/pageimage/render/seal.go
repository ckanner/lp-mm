package render

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// The numbers are those of Linux on amd64. Nothing is drawn anywhere else.
const (
	sysMmap, sysMprotect, sysClone, sysPrctl, sysTgkill, sysSeccomp = 9, 10, 56, 157, 234, 317

	noNewPrivileges = 38         // prctl
	setFilter       = 1          // seccomp, for every thread with syncThreads
	syncThreads     = 1          //
	machine         = 0xc000003e // AUDIT_ARCH_X86_64
	killProcess     = 0x80000000
	allow           = 0x7fff0000
	answerInvalid   = 0x00050000 | uint32(syscall.EINVAL)
	executable      = 4       // PROT_EXEC
	threads         = 0x10000 // CLONE_THREAD
)

// calls are what memory, threads and the open streams need.
var calls = []uint32{
	0, 1, 3, 11, 13, 14, 15, // read, write, close, munmap, rt_sigaction, rt_sigprocmask, rt_sigreturn
	24, 28, 35, 39, 60, 131, // sched_yield, madvise, nanosleep, getpid, exit, sigaltstack
	186, 202, 219, 228, 231, // gettid, futex, restart_syscall, clock_gettime, exit_group
	233, 281, 318, // epoll_ctl, epoll_pwait, getrandom
}

// instruction is struct sock_filter, and program struct sock_fprog.
type instruction struct {
	code    uint16
	yes, no uint8
	value   uint32
}

type program struct {
	length uint16
	first  *instruction
}

// filter ends the process at the first call that is not on the list. Memory never
// becomes executable, only threads are made, and only those of this process get a
// signal, which Go sends to one that has run for long.
func filter(own uint32) []instruction {
	const load, equal, bits, answer = 0x20, 0x15, 0x45, 0x06
	const number, architecture, first, third = 0, 4, 16, 32 // Where the call and its arguments are.
	p := []instruction{{load, 0, 0, architecture}, {equal, 1, 0, machine}, {answer, 0, 0, killProcess}, {load, 0, 0, number}}
	for _, c := range calls {
		p = append(p, instruction{equal, 0, 1, c}, instruction{answer, 0, 0, allow})
	}
	for _, c := range []uint32{sysMmap, sysMprotect} {
		p = append(p, instruction{equal, 0, 4, c}, instruction{load, 0, 0, third}, instruction{bits, 0, 1, executable}, instruction{answer, 0, 0, killProcess}, instruction{answer, 0, 0, allow})
	}
	return append(p, instruction{equal, 0, 4, sysTgkill}, instruction{load, 0, 0, first}, instruction{equal, 1, 0, own}, instruction{answer, 0, 0, killProcess}, instruction{answer, 0, 0, allow},
		instruction{equal, 0, 4, sysClone}, instruction{load, 0, 0, first}, instruction{bits, 1, 0, threads}, instruction{answer, 0, 0, killProcess}, instruction{answer, 0, 0, allow},
		// Go gives its memory a name, and carries on when it may not.
		instruction{equal, 0, 1, sysPrctl}, instruction{answer, 0, 0, answerInvalid}, instruction{answer, 0, 0, killProcess})
}

func raw(number, a, b, c uintptr) (uintptr, syscall.Errno) {
	r, _, errno := syscall.RawSyscall(number, a, b, c)
	return r, errno
}

// bound ends the process before it takes what the console needs. The kernel stops
// it first when memory runs out.
func (k kernel) bound() error {
	if k.os != "linux" || k.arch != "amd64" {
		return errors.New("a document is only opened on linux/amd64, where the process can be confined")
	}
	return errors.Join(k.limit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: 2 * linear, Max: 2 * linear}),
		k.limit(syscall.RLIMIT_CORE, &syscall.Rlimit{}),
		k.write("/proc/self/oom_score_adj", []byte("1000"), 0))
}

// seal takes everything else from the process, for good.
func (k kernel) seal() error {
	runtime.LockOSThread()              // Both calls are about the thread that makes them.
	list := filter(uint32(os.Getpid())) //nolint:gosec // The kernel counts them up to 2^22.
	p := &program{uint16(len(list)), &list[0]}
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(p)
	pin.Pin(p.first)
	if _, errno := k.call(sysPrctl, noNewPrivileges, 1, 0); errno != 0 {
		return fmt.Errorf("could not confine the process: %w", errno)
	}
	if thread, errno := k.call(sysSeccomp, setFilter, syncThreads, uintptr(unsafe.Pointer(p))); errno != 0 || thread != 0 {
		return fmt.Errorf("could not confine the process: %d %w", thread, errno)
	}
	return nil
}
