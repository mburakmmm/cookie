package linux

// Linux/x86-64 syscall numbers (arch/x86/entry/syscalls/syscall_64.tbl).
// Those asm-generic has no counterpart for are in compat_amd64.go.
const (
	nrPtrace, nrProcessVMReadv, nrProcessVMWritev                                                                                                    = 101, 310, 311
	nrExecveat, nrNameToHandleAt, nrOpenByHandleAt                                                                                                   = 322, 303, 304
	nrIoprioSet, nrIoprioGet                                                                                                                         = 251, 252
	nrKcmp                                                                                                                                           = 312
	nrMqOpen, nrMqUnlink, nrMqSend, nrMqReceive, nrMqNotify, nrMqGetsetattr                                                                          = 240, 241, 242, 243, 244, 245
	nrEpollPwait2                                                                                                                                    = 441
	nrOpenTree, nrMoveMount, nrFsopen, nrFsconfig, nrFsmount, nrFspick, nrOpenat2, nrMountSetattr                                                    = 428, 429, 430, 431, 432, 433, 437, 442
	nrLandlockCreateRuleset, nrLandlockAddRule, nrLandlockRestrictSelf                                                                               = 444, 445, 446
	nrSeccomp                                                                                                                                        = 317
	nrInotifyInit1, nrInotifyAddWatch, nrInotifyRmWatch                                                                                              = 294, 254, 255
	auditArch                                                                                                                                        = 0xc000003e
	nrFallocate, nrPreadv, nrPwritev, nrRecvmmsg, nrSendmmsg, nrMemfdCreate, nrCopyFileRange, nrPreadv2                                              = 285, 295, 296, 299, 307, 319, 326, 327
	nrPwritev2                                                                                                                                       = 328
	nrGetitimer, nrSetitimer, nrTimerfdCreate, nrTimerfdSettime, nrTimerfdGettime, nrTimerCreate, nrTimerSettime, nrTimerGettime                     = 36, 38, 283, 286, 287, 222, 223, 224
	nrTimerGetoverrun, nrTimerDelete                                                                                                                 = 225, 226
	nrSetRobustList, nrGetRobustList, nrSchedSetparam, nrSchedSetscheduler, nrSchedGetscheduler, nrSchedGetparam, nrSchedSetaffinity, nrSchedPrioMax = 273, 274, 142, 144, 145, 143, 203, 146
	nrSchedPrioMin, nrSchedRRInterval, nrGetcpu                                                                                                      = 147, 148, 309
	nrSetpriority, nrGetpriority, nrCapget, nrCapset, nrMlock, nrMunlock, nrMlockall, nrMunlockall                                                   = 141, 140, 125, 126, 149, 150, 151, 152
	nrFadvise64, nrReadahead                                                                                                                         = 221, 187
	nrSignalfd4, nrWaitid, nrRtSigqueueinfo, nrRtTgsigqueueinfo, nrPidfdSendSignal, nrPidfdOpen, nrClone3, nrSplice                                  = 289, 247, 129, 297, 424, 434, 435, 275
	nrTee                                                                                                                                            = 276
	nrGetcwd, nrDup, nrDup3, nrFcntl, nrIoctl, nrOpenat, nrClose, nrCloseRange                                                                       = 79, 32, 292, 72, 16, 257, 3, 436
	nrSyslog, nrFlock, nrSetfsuid, nrSetfsgid                                                                                                        = 103, 73, 122, 123
	nrRead, nrWrite, nrReadv, nrWritev, nrExit, nrExitGroup, nrSetTIDAddr, nrFutex                                                                   = 0, 1, 19, 20, 60, 231, 218, 202
	nrNanosleep, nrClockGettime, nrClockGetres                                                                                                       = 35, 228, 229
	nrSchedGetaffinity, nrSchedYield, nrKill, nrTkill, nrTgkill, nrSigaltstack, nrRtSigaction, nrRtSigprocmask                                       = 204, 24, 62, 200, 234, 131, 13, 14
	nrRtSigreturn                                                                                                                                    = 15
	nrSetgid, nrSetuid, nrUname, nrGetrlimit, nrGetpid, nrGetppid, nrGetuid, nrGeteuid                                                               = 106, 105, 63, 97, 39, 110, 102, 107
	nrGetgid, nrGetegid                                                                                                                              = 104, 108
	nrGettid, nrBrk, nrMunmap, nrClone, nrExecve, nrMmap, nrMprotect, nrMadvise                                                                      = 186, 12, 11, 56, 59, 9, 10, 28
	nrWait4, nrPrlimit64, nrGetrandom, nrSetrlimit                                                                                                   = 61, 302, 318, 160
	nrUnshare, nrSetns, nrPivotRoot, nrSetdomainname                                                                                                 = 272, 308, 155, 171
	nrGetpgid, nrSetpgid, nrPrctl, nrEventfd2, nrEpollCreate1, nrEpollCtl, nrEpollPwait, nrPread64                                                   = 121, 109, 157, 290, 291, 233, 281, 17
	nrPwrite64, nrLseek, nrGetdents64, nrNewfstatat, nrFstat                                                                                         = 18, 8, 217, 262, 5
	nrStatx, nrFaccessat, nrFaccessat2, nrMkdirat, nrMknodat, nrUnlinkat, nrSymlinkat, nrLinkat                                                      = 332, 269, 439, 258, 259, 263, 266, 265
	nrRenameat, nrRenameat2, nrReadlinkat                                                                                                            = 264, 316, 267
	nrFchmod, nrFchmodat, nrFchownat, nrFchown, nrUtimensat, nrFchmodat2, nrTruncate, nrFtruncate                                                    = 91, 268, 260, 93, 280, 452, 76, 77
	nrFsync, nrFdatasync, nrSync, nrSyncfs                                                                                                           = 74, 75, 162, 306
	nrSwapon, nrSwapoff                                                                                                                              = 167, 168
	nrChdir, nrFchdir, nrChroot, nrUmask, nrStatfs, nrFstatfs, nrSendfile, nrPipe2                                                                   = 80, 81, 161, 95, 137, 138, 40, 293
	nrPpoll, nrPselect6, nrSetsid, nrGetsid                                                                                                          = 271, 270, 112, 124
	nrSetresuid, nrSetresgid, nrGetresuid, nrGetresgid, nrSetreuid, nrSetregid, nrGetgroups, nrSetgroups                                             = 117, 119, 118, 120, 113, 114, 115, 116
	nrSysinfo, nrTimes, nrGetrusage, nrReboot, nrMremap, nrClockNanosleep, nrRtSigsuspend, nrRtSigpending                                            = 99, 100, 98, 169, 25, 230, 130, 127
	nrMount, nrUmount2, nrSethostname                                                                                                                = 165, 166, 170
	nrPersonality, nrMembarrier, nrGettimeofday, nrSettimeofday, nrAdjtimex, nrClockSettime, nrClockAdjtime, nrRtSigtimedwait                        = 135, 324, 96, 164, 159, 227, 305, 128
	nrMsync                                                                                                                                          = 26
	nrSocket, nrSocketpair, nrBind, nrListen, nrAccept, nrConnect, nrGetsockname, nrGetpeername                                                      = 41, 53, 49, 50, 43, 42, 51, 52
	nrSendto, nrRecvfrom                                                                                                                             = 44, 45
	nrSetsockopt, nrGetsockopt, nrShutdown, nrSendmsg, nrRecvmsg, nrAccept4                                                                          = 54, 55, 48, 46, 47, 288
	nrSetxattr, nrLsetxattr, nrFsetxattr, nrGetxattr, nrLgetxattr, nrFgetxattr, nrListxattr, nrLlistxattr                                            = 188, 189, 190, 191, 192, 193, 194, 195
	nrFlistxattr, nrRemovexattr, nrLremovexattr, nrFremovexattr                                                                                      = 196, 197, 198, 199
)

const (
	machine      = "x86_64"              // uname, AT_PLATFORM
	emNative     = 62                    // EM_X86_64
	userLimit    = 0x0000_7fff_ffff_f000 // TASK_SIZE
	hwcapMask    = 1<<32 - 1             // AT_HWCAP: CPUID 1's EDX
	rootTypeName = "x86-64"
	rootType     = "4f68bce3-e8cd-4db1-96e7-fbcaf984b709" // "Root Partition (amd64/x86_64)"

	oDirect, oLargefile, oDirectory, oNofollow = 040000, 0100000, 0200000, 0400000

	epollEventSize, epollEventData = 12, 4 // struct epoll_event is packed
	statSize                       = 144
)

// putStatHead writes what struct stat has before st_size.
func putStatHead(b []byte, dev, ino, rdev uint64, mode, nlink, uid, gid uint32) {
	put64(b[0:], dev)
	put64(b[8:], ino)
	put64(b[16:], uint64(nlink))
	put32(b[24:], mode)
	put32(b[28:], uid)
	put32(b[32:], gid)
	put64(b[40:], rdev)
}
