// A screen whose light the firmware sets, for QEMU, which has none: on the
// display adapter in slot 7. Setting 40 tells of the key for more, 50 of the
// key for less. iasl -p ssdt ssdt.asl
DefinitionBlock ("", "SSDT", 1, "COOKIE", "LIGHT", 1)
{
    External (\_SB.PCI0.S38, DeviceObj)
    Scope (\_SB.PCI0.S38)
    {
        Name (KEYS, 0)
        Method (_DOS, 1) { KEYS = Arg0 }
        Method (_DOD) { Return (Package () { 0x80000110 }) }
        Device (LCD0)
        {
            Name (_ADR, 0x0110)
            Name (LEVL, 60)
            Method (_BCL) { Return (Package () { 80, 50, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100 }) }
            Method (_BCM, 1)
            {
                LEVL = Arg0
                If (Arg0 == 40) { Notify (LCD0, 0x86) }
                If (Arg0 == 50) { Notify (LCD0, 0x87) }
            }
            Method (_BQC) { Return (LEVL) }
        }
    }
}
