    // LIST { a, b } is what scripts/amlref.py makes a package of values of.
    // One method, one question. References, scopes, stores into every kind
    // of place, loops, fields, what a method sees and leaves behind.
    Name (NI, 0x1234)
    Name (NS, "seven")
    Name (NB, Buffer (6) { 1, 2, 3, 4, 5, 6 })
    Name (NP, Package (4) { 10, "ten", Buffer () { 0x10 }, Package () { 7, NI, \SBAT.DEEP } })
    Name (NE, Package (6) { 1, 2 })
    Device (SBAT) { Name (DEEP, 0x77) Name (_ADR, 5) Method (UP) { Return (NI) } Method (SELF) { Return (DEEP) }
      Device (INNR) { Name (_ADR, 6) Method (LOOK) { Return (DEEP) } Method (BACK) { Return (^^DEEP) } Method (ROOT) { Return (\NI) } } }
    Scope (\SBAT.INNR) { Name (LATR, 0x99) }
    Method (H000) { Return (NI) }
    Method (H001) { Return (NP) }
    Method (H002) { Return (NE) }
    Method (H003) { Return (\SBAT.INNR.LOOK ()) }
    Method (H004) { Return (\SBAT.INNR.BACK ()) }
    Method (H005) { Return (\SBAT.INNR.ROOT ()) }
    Method (H006) { Return (\SBAT.INNR.LATR) }
    Method (H007) { Return (\SBAT.UP ()) }
    // implicit conversions into names
    Method (H010) { Name (X, 5) Store ("1F", X) Return (X) }
    Method (H011) { Name (X, 5) Store (Buffer () { 0x21, 0x43 }, X) Return (X) }
    Method (H012) { Name (X, "abc") Store (0x1A, X) Return (X) }
    Method (H013) { Name (X, "abc") Store (Buffer () { 0x21, 0x43 }, X) Return (X) }
    Method (H014) { Name (X, Buffer (6) { 9, 9, 9, 9, 9, 9 }) Store (0x1A, X) Return (X) }
    Method (H015) { Name (X, Buffer (6) { 9, 9, 9, 9, 9, 9 }) Store ("abc", X) Return (X) }
    Method (H016) { Name (X, Buffer (2) { 9, 9 }) Store ("abcdef", X) Return (X) }
    Method (H017) { Name (X, Buffer (2) { 9, 9 }) Store (Buffer () { 1, 2, 3, 4 }, X) Return (X) }
    Method (H018) { Name (X, 5) CopyObject ("1F", X) Return (X) }
    Method (H019) { Name (X, "s") CopyObject (Package () { 1, 2 }, X) Return (X) }
    Method (H01A) { Name (X, Package () { 1, 2 }) Store (Package () { "a" }, X) Return (X) }
    Method (H01B) { Name (X, 5) Store ("zz", X) Return (X) }
    Method (H01C) { Name (X, 5) Store ("0x1F", X) Return (X) }
    Method (H01D) { Name (X, 5) Store ("", X) Return (X) }
    // locals take the type
    Method (H020) { Store (5, Local0) Store ("abc", Local0) Return (Local0) }
    Method (H021) { Store (NB, Local0) Store (0xFF, Index (Local0, 1)) LIST { Local0, NB } }
    Method (H022) { Store (Package () { 1, 2 }, Local0) Store (Local0, Local1) Store (9, Index (Local1, 0)) Return (Local0) }
    Method (H023) { Store (Package () { 1, 2 }, Local0) Store (Local0, Local1) Store (9, Index (Local1, 0)) Return (Local1) }
    // references
    Method (H030) { Store (RefOf (NI), Local0) Return (DerefOf (Local0)) }
    Method (H031) { Name (X, 1) Store (RefOf (X), Local0) Store (7, Local0) Return (X) }
    Method (S032, 1) { Store (0x55, Arg0) }
    Method (H032) { Name (X, 1) S032 (RefOf (X)) Return (X) }
    Method (H033) { Name (X, 1) S032 (X) Return (X) }
    Method (H034) { Store (1, Local0) S032 (RefOf (Local0)) Return (Local0) }
    Method (H035) { Store (Index (NP, 1), Local0) Return (DerefOf (Local0)) }
    Method (H036) { Return (DerefOf (Index (NP, 3))) }
    Method (H037) { Return (DerefOf (Index (DerefOf (Index (NP, 3)), 1))) }
    Method (H038) { Return (DerefOf (Index (NB, 3))) }
    Method (H039) { Return (DerefOf (Index ("hello", 1))) }
    Method (H03A) { Store ("\\NI", Local0) Return (DerefOf (Local0)) }
    Method (H03B) { Return (DerefOf (Index (NP, 9))) }
    Method (H03C) { Return (DerefOf (Index (NE, 4))) }
    Method (H03D) { Name (P, Package () { 1, "two", Buffer () { 3 } }) Store ("new", Index (P, 0)) Store (5, Index (P, 1)) Store (Package () { 6 }, Index (P, 2)) Return (P) }
    Method (H03E) { Name (B, Buffer () { 1, 2, 3 }) Store (0x1234, Index (B, 0)) Store ("A", Index (B, 1)) Return (B) }
    Method (H03F) { Store ("hello", Local0) Store (0x4A, Index (Local0, 0)) Return (Local0) }
    Method (H040) { Return (CondRefOf (NI, Local0)) }
    Method (H041) { CondRefOf (NI, Local0) Return (DerefOf (Local0)) }
    Method (H042) { Return (CondRefOf (\NOTT, Local0)) }
    External (\NOTT)
    Method (S043, 1) { Return (Add (Arg0, 1)) }
    Method (H043) { Return (S043 (S043 (S043 (1)))) }
    Method (S044, 1) { Store (3, Index (Arg0, 0)) }
    Method (H044) { Name (P, Package () { 1, 2 }) S044 (P) Return (P) }
    Method (H045) { Name (P, Buffer () { 1, 2 }) S044 (P) Return (P) }
    Method (H046) { Store (Buffer () { 1, 2 }, Local0) S044 (Local0) Return (Local0) }
    Method (S047, 1) { Increment (Arg0) Return (Arg0) }
    Method (H047) { Name (X, 5) S047 (X) Return (X) }
    Method (H048) { Name (X, 5) Return (S047 (X)) }
    Method (H049) { Name (X, 5) S047 (RefOf (X)) Return (X) }
    // sizes and kinds
    Method (H050) { Return (SizeOf (NS)) }
    Method (H051) { Return (SizeOf (NB)) }
    Method (H052) { Return (SizeOf (NP)) }
    Method (H053) { LIST { ObjectType (NI), ObjectType (NS), ObjectType (NB), ObjectType (NP), ObjectType (SBAT), ObjectType (H052), ObjectType (MTX0), ObjectType (EVT0), ObjectType (REG0), ObjectType (F000), ObjectType (Local0) } }
    Method (H054) { Store (NB, Local0) Return (ObjectType (Local0)) }
    Method (H055) { Store (Index (NP, 1), Local0) Return (ObjectType (Local0)) }
    Method (H056) { Return (ObjectType (Index (NP, 3))) }
    Method (H057) { Store (RefOf (NS), Local0) Return (ObjectType (Local0)) }
    Method (H058) { Return (ObjectType (Debug)) }
    Method (H059) { CreateByteField (NB, 0, BBBB) Return (ObjectType (BBBB)) }
    // loops and jumps
    Method (H060) { Store (0, Local0) Store (0, Local1) While (LLess (Local0, 10)) { Increment (Local0) If (LEqual (Local0, 3)) { Continue } If (LEqual (Local0, 7)) { Break } Add (Local1, Local0, Local1) } Return (Local1) }
    Method (H061) { Store (4, Local0) While (Local0) { Store (3, Local1) While (Local1) { If (LAnd (LEqual (Local0, 2), LEqual (Local1, 2))) { Return (Concatenate ("in ", "the middle")) } Decrement (Local1) } Decrement (Local0) } Return ("end") }
    Method (H062) { If (0) { Return (1) } ElseIf (LEqual (NI, 0x1234)) { Return (2) } Else { Return (3) } }
    Method (H063) { Switch (ToInteger (NI)) { Case (1) { Return ("one") } Case (Package () { 0x1233, 0x1234 }) { Return ("it") } Default { Return ("other") } } Return ("none") }
    Method (H064) { Store (0, Local0) While (1) { If (LGreater (Local0, 5)) { Break } Increment (Local0) } Return (Local0) }
    // names in methods, and again
    Method (S070, 1) { Name (TMP0, 0) Add (Arg0, 1, TMP0) If (LLess (Arg0, 1)) { Return (TMP0) } Return (Multiply (TMP0, 2)) }
    Method (H070) { Store (S070 (0), Local0) Store (S070 (5), Local1) LIST { Local0, Local1 } }
    Method (S071, 1) { If (LLessEqual (Arg0, 1)) { Return (1) } Return (Multiply (Arg0, S071 (Subtract (Arg0, 1)))) }
    Method (H071) { Return (S071 (10)) }
    // fields of buffers
    Method (H080) { Name (B, Buffer (8) { 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88 }) CreateField (B, 4, 8, FLD0) CreateWordField (B, 1, FLD1) CreateDWordField (B, 2, FLD2) CreateBitField (B, 0, FLD3) CreateByteField (B, 7, FLD4) CreateQWordField (B, 0, FLD5) LIST { FLD0, FLD1, FLD2, FLD3, FLD4, FLD5 } }
    Method (H081) { Name (B, Buffer (8) { }) CreateField (B, 3, 13, FLD0) Store (0xFFFF, FLD0) Return (B) }
    Method (H082) { Name (B, Buffer (12) { 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12 }) CreateField (B, 4, 80, FLD0) Return (FLD0) }
    Method (H083) { Name (B, Buffer (12) { }) CreateField (B, 4, 80, FLD0) Store (Buffer () { 1, 2, 3 }, FLD0) Return (B) }
    Method (H084) { Name (B, Buffer (12) { }) CreateField (B, 4, 80, FLD0) Store ("text", FLD0) Return (B) }
    Method (H085) { Name (B, Buffer (12) { }) CreateDWordField (B, 0, FLD0) Store ("1234", FLD0) Return (B) }
    Method (H086) { Store (Buffer (4) { 1, 2, 3, 4 }, Local0) CreateWordField (Local0, 1, FLD0) Store (0xAABB, FLD0) Return (Local0) }
    // operation regions
    OperationRegion (REG0, SystemMemory, 0x10000, 0x40)
    Field (REG0, ByteAcc, NoLock, Preserve) { F000, 8, F001, 4, F002, 12, F003, 1, Offset (4), F004, 32, F005, 64, F006, 128 }
    Field (REG0, DWordAcc, NoLock, WriteAsOnes) { Offset (0x20), G000, 4, G001, 8 }
    Field (REG0, DWordAcc, NoLock, WriteAsZeros) { Offset (0x24), G002, 4, G003, 8 }
    Field (REG0, WordAcc, NoLock, Preserve) { Offset (0x28), G004, 8, G005, 20, Offset (0x2C), IDXR, 8, DATR, 8 }
    Field (REG0, AnyAcc, NoLock, Preserve) { Offset (0x20), RAW0, 32, RAW1, 32, RAW2, 32 }
    IndexField (IDXR, DATR, ByteAcc, NoLock, Preserve) { Offset (3), IFL0, 8, IFL1, 16 }
    BankField (REG0, F000, 5, ByteAcc, NoLock, Preserve) { Offset (0x30), BNK0, 8 }
    OperationRegion (REG1, SystemIO, 0x500, 8)
    Field (REG1, WordAcc, NoLock, Preserve) { P000, 16, P001, 3, P002, 13 }
    Method (H090) { Store (0xAB, F000) Store (0xC, F001) Store (0xDEF, F002) Store (1, F003) LIST { F000, F001, F002, F003 } }
    Method (H091) { Store (0x12345678, F004) Store (0x1122334455667788, F005) LIST { F004, F005 } }
    Method (H092) { Store (Buffer () { 1, 2, 3, 4, 5 }, F006) Return (F006) }
    Method (H093) { Store (0xA5, G001) Return (RAW0) }
    Method (H094) { Store (0xA5, G003) Return (RAW1) }
    Method (H095) { Store (0xABCDE, G005) Store (0x77, G004) LIST { G005, G004, RAW2 } }
    Method (H096) { Store (0x5A, IFL0) LIST { IDXR, DATR } }
    Method (H097) { Store (0x5AA5, IFL1) LIST { IDXR, DATR } }
    Method (H098) { Store (0x42, BNK0) LIST { F000, BNK0 } }
    Method (H099) { Store (0xBEEF, P000) Store (0xFFF, P002) Store (2, P001) LIST { P000, P001, P002 } }
    Method (H09A) { Store ("A1", F000) Return (F000) }
    Method (H09B) { Store (0, F000) Increment (F000) Or (F000, 0x80, F000) Return (F000) }
    // mutexes and events
    Mutex (MTX0, 0)
    Event (EVT0)
    Method (H0A0) { Store (Acquire (MTX0, 0xFFFF), Local0) Release (MTX0) Return (Local0) }
    Method (H0A1) { Reset (EVT0) Signal (EVT0) Return (Wait (EVT0, 100)) }
    Method (H0A2) { Reset (EVT0) Return (Wait (EVT0, 1)) }
    // Match
    Name (MPKG, Package () { 1981, 1983, 1985, 1987, 1989, 1990, 1991, 1993, 1995, 1997, 1999, 2001 })
    Method (H0B0) { Return (Match (MPKG, MEQ, 1993, MTR, 0, 0)) }
    Method (H0B1) { Return (Match (MPKG, MGE, 1984, MLT, 2000, 3)) }
    Method (H0B2) { Return (Match (MPKG, MGT, 3000, MTR, 0, 0)) }
    Method (H0B3) { Return (Match (Package () { "a", 5, "b" }, MEQ, "b", MTR, 0, 0)) }
    Method (H0B4) { Return (Match (MPKG, MLE, 1983, MGT, 1981, 0)) }
    // resources
    Method (H0C0) { Return (ConcatenateResTemplate (ResourceTemplate () { IRQNoFlags () { 1 } }, ResourceTemplate () { IO (Decode16, 0x60, 0x60, 1, 1) })) }
    // aliases
    Alias (NI, ALI0)
    Alias (H000, ALI1)
    Method (H0D0) { LIST { ALI0, ALI1 () } }
    // errors
    Method (H0E0) { Return (Divide (5, 0)) }
    Method (H0E1) { Return (Local3) }
    Method (H0E2) { Store (Package () { 1 }, Local0) Return (Add (Local0, 1)) }
    Method (H0E3) { Return (Index (NB, 77)) }
    Method (H0E4) { Name (B, Buffer (2) { }) CreateDWordField (B, 0, FLD0) Return (FLD0) }
    Method (H0E5) { Store (0, Local0) }
    Method (H0E6) { Return (FromBCD (0x1234)) }
    Method (H0E7) { Return (ToBCD (1234)) }
    Method (H0E8) { Divide (17, 5, Local0, Local1) LIST { Local0, Local1 } }
    Method (H0E9) { Return (VPKG (5)) }
    Method (VPKG, 1) { Name (PP, Package (Arg0) { 1, 2 }) Return (PP) }
    Method (H0EA) { Return (Not (0)) }
    Method (H0EB) { Return (Subtract (1, 2)) }
