package linux

// Linux/arm64 syscall numbers (asm-generic/unistd.h).
const (
	nrPtrace, nrProcessVMReadv, nrProcessVMWritev                                                 = 117, 270, 271
	nrExecveat, nrNameToHandleAt, nrOpenByHandleAt                                                = 281, 264, 265
	nrIoprioSet, nrIoprioGet                                                                      = 30, 31
	nrKcmp                                                                                        = 272
	nrMqOpen, nrMqUnlink, nrMqSend, nrMqReceive, nrMqNotify, nrMqGetsetattr                       = 180, 181, 182, 183, 184, 185
	nrEpollPwait2                                                                                 = 441
	nrOpenTree, nrMoveMount, nrFsopen, nrFsconfig, nrFsmount, nrFspick, nrOpenat2, nrMountSetattr = 428, 429, 430, 431, 432, 433, 437, 442
	nrLandlockCreateRuleset, nrLandlockAddRule, nrLandlockRestrictSelf                            = 444, 445, 446
	nrSeccomp                                                                                     = 277
	nrInotifyInit1, nrInotifyAddWatch, nrInotifyRmWatch                                           = 26, 27, 28
	auditArch                                                                                     = 0xc00000b7
	nrFallocate, nrPreadv, nrPwritev, nrRecvmmsg, nrSendmmsg                                      = 47, 69, 70, 243, 269
	nrMemfdCreate, nrCopyFileRange, nrPreadv2, nrPwritev2                                         = 279, 285, 286, 287
	nrGetitimer, nrSetitimer                                                                      = 102, 103
	nrTimerfdCreate, nrTimerfdSettime, nrTimerfdGettime                                           = 85, 86, 87
	nrTimerCreate, nrTimerGettime, nrTimerGetoverrun, nrTimerSettime, nrTimerDelete               = 107, 108, 109, 110, 111
	nrSetRobustList, nrGetRobustList                                                              = 99, 100
	nrSchedSetparam, nrSchedSetscheduler, nrSchedGetscheduler, nrSchedGetparam                    = 118, 119, 120, 121
	nrSchedSetaffinity, nrSchedPrioMax, nrSchedPrioMin, nrSchedRRInterval, nrGetcpu               = 122, 125, 126, 127, 168
	nrSetpriority, nrGetpriority, nrCapget, nrCapset                                              = 140, 141, 90, 91
	nrMlock, nrMunlock, nrMlockall, nrMunlockall, nrFadvise64, nrReadahead                        = 228, 229, 230, 231, 223, 213
	nrSignalfd4, nrWaitid                                                                         = 74, 95
	nrRtSigqueueinfo, nrRtTgsigqueueinfo                                                          = 138, 240
	nrPidfdSendSignal, nrPidfdOpen, nrClone3                                                      = 424, 434, 435
	nrSplice, nrTee                                                                               = 76, 77
	nrGetcwd, nrDup, nrDup3, nrFcntl, nrIoctl, nrOpenat, nrClose                                  = 17, 23, 24, 25, 29, 56, 57
	nrCloseRange, nrSyslog                                                                        = 436, 116
	nrFlock                                                                                       = 32
	nrSetfsuid, nrSetfsgid                                                                        = 151, 152
	nrRead, nrWrite, nrReadv, nrWritev, nrExit, nrExitGroup, nrSetTIDAddr                         = 63, 64, 65, 66, 93, 94, 96
	nrFutex, nrNanosleep, nrClockGettime, nrClockGetres                                           = 98, 101, 113, 114
	nrSchedGetaffinity, nrSchedYield, nrKill, nrTkill, nrTgkill                                   = 123, 124, 129, 130, 131
	nrSigaltstack, nrRtSigaction, nrRtSigprocmask, nrRtSigreturn                                  = 132, 134, 135, 139
	nrSetgid, nrSetuid, nrUname, nrGetrlimit                                                      = 144, 146, 160, 163
	nrGetpid, nrGetppid, nrGetuid, nrGeteuid, nrGetgid, nrGetegid                                 = 172, 173, 174, 175, 176, 177
	nrGettid, nrBrk, nrMunmap, nrClone, nrExecve, nrMmap, nrMprotect                              = 178, 214, 215, 220, 221, 222, 226
	nrMadvise, nrWait4, nrPrlimit64, nrGetrandom                                                  = 233, 260, 261, 278
	nrSetrlimit                                                                                   = 164
	nrGetpgid, nrSetpgid                                                                          = 155, 154
	nrUnshare, nrSetns, nrPivotRoot, nrSetdomainname                                              = 97, 268, 41, 162
	nrPrctl                                                                                       = 167
	nrEventfd2, nrEpollCreate1, nrEpollCtl, nrEpollPwait                                          = 19, 20, 21, 22
	nrPread64, nrPwrite64, nrLseek, nrGetdents64, nrNewfstatat, nrFstat                           = 67, 68, 62, 61, 79, 80
	nrStatx, nrFaccessat, nrFaccessat2, nrMkdirat, nrMknodat, nrUnlinkat                          = 291, 48, 439, 34, 33, 35
	nrSymlinkat, nrLinkat, nrRenameat, nrRenameat2, nrReadlinkat                                  = 36, 37, 38, 276, 78
	nrFchmod, nrFchmodat, nrFchownat, nrFchown, nrUtimensat, nrFchmodat2                          = 52, 53, 54, 55, 88, 452
	nrTruncate, nrFtruncate, nrFsync, nrFdatasync, nrSync, nrSyncfs                               = 45, 46, 82, 83, 81, 267
	nrSwapon, nrSwapoff                                                                           = 224, 225
	nrChdir, nrFchdir, nrChroot, nrUmask, nrStatfs, nrFstatfs, nrSendfile                         = 49, 50, 51, 166, 43, 44, 71
	nrPipe2, nrPpoll, nrPselect6, nrSetsid, nrGetsid                                              = 59, 73, 72, 157, 156
	nrSetresuid, nrSetresgid, nrGetresuid, nrGetresgid                                            = 147, 149, 148, 150
	nrSetreuid, nrSetregid, nrGetgroups, nrSetgroups                                              = 145, 143, 158, 159
	nrSysinfo, nrTimes, nrGetrusage, nrReboot, nrMremap                                           = 179, 153, 165, 142, 216
	nrClockNanosleep, nrRtSigsuspend, nrRtSigpending                                              = 115, 133, 136
	nrMount, nrUmount2, nrSethostname                                                             = 40, 39, 161
	nrPersonality, nrMembarrier                                                                   = 92, 283
	nrGettimeofday, nrSettimeofday, nrAdjtimex, nrClockSettime, nrClockAdjtime                    = 169, 170, 171, 112, 266
	nrRtSigtimedwait                                                                              = 137
	nrMsync                                                                                       = 227
	nrSocket, nrSocketpair, nrBind, nrListen, nrAccept, nrConnect                                 = 198, 199, 200, 201, 202, 203
	nrGetsockname, nrGetpeername, nrSendto, nrRecvfrom                                            = 204, 205, 206, 207
	nrSetsockopt, nrGetsockopt, nrShutdown, nrSendmsg, nrRecvmsg, nrAccept4                       = 208, 209, 210, 211, 212, 242
	nrSetxattr, nrLsetxattr, nrFsetxattr                                                          = 5, 6, 7
	nrGetxattr, nrLgetxattr, nrFgetxattr                                                          = 8, 9, 10
	nrListxattr, nrLlistxattr, nrFlistxattr                                                       = 11, 12, 13
	nrRemovexattr, nrLremovexattr, nrFremovexattr                                                 = 14, 15, 16
)

const (
	machine      = "aarch64"             // uname, AT_PLATFORM
	emNative     = 183                   // EM_AARCH64
	userLimit    = 0x0000_8000_0000_0000 // TASK_SIZE
	hwcapMask    = ^uint64(1 << 11)      // AT_HWCAP without HWCAP_CPUID: MRS emulation for EL0 is not provided
	rootTypeName = "arm64"
	rootType     = "b921b045-1df0-41c3-af44-4c6f280d3fae" // "Root Partition (64-bit ARM/AArch64)"

	oDirectory, oNofollow, oDirect, oLargefile = 040000, 0100000, 0200000, 0400000

	epollEventSize, epollEventData = 16, 8
	statSize                       = 128
)

// putStatHead writes what struct stat has before st_size.
func putStatHead(b []byte, dev, ino, rdev uint64, mode, nlink, uid, gid uint32) {
	put64(b[0:], dev)
	put64(b[8:], ino)
	put32(b[16:], mode)
	put32(b[20:], nlink)
	put32(b[24:], uid)
	put32(b[28:], gid)
	put64(b[32:], rdev)
}

// syscallArch: every system call here is one of the generic table.
func (k *Kernel) syscallArch(t *Thread, nr *uint64, a *[6]uint64) (v int64, done bool) {
	return 0, false
}
