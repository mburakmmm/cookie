// A battery, a charger and a lid for QEMU, which has none. The host says how
// they are, by a byte to the second serial port: bits 0-1 _BST's state (1
// discharging, 2 charging), bit 2 the charger, bit 3 the lid is closed, bit 4
// the battery is there, bits 5-7 the charge in eighths. iasl -p ssdt ssdt.asl
DefinitionBlock ("", "SSDT", 1, "COOKIE", "BATTERY", 1)
{
    Scope (\_SB)
    {
        OperationRegion (UART, SystemIO, 0x2F8, 8)
        Field (UART, ByteAcc, NoLock, Preserve) { DATA, 8, Offset (5), DRDY, 1 }
        Name (HOST, 0xF5)
        Method (NEWS, 0, Serialized) { If (DRDY) { HOST = DATA } Return (HOST) }
        Device (ACAD)
        {
            Name (_HID, "ACPI0003")
            Method (_PSR) { Return ((NEWS () >> 2) & 1) }
        }
        Device (BAT1)
        {
            Name (_HID, EisaId ("PNP0C0A"))
            Name (_UID, 0)
            Method (_STA) { If (NEWS () & 0x10) { Return (0x1F) } Return (0x0F) }
            Method (_BIF, 0, Serialized) { Return (Package () { 1, 4000, 3600, 1, 11550, 500, 180, 10, 10, "TEST1", "00123", "Li-ion", "Nobody" }) }
            Method (_BST, 0, Serialized)
            {
                Name (P, Package () { 0, 1200, 0, 11400 })
                Local0 = NEWS ()
                P [0] = Local0 & 3
                P [2] = ((Local0 >> 5) + 1) * 450
                Return (P)
            }
        }
        Device (BAT2) // counts in mWh, and does not know its rate
        {
            Name (_HID, EisaId ("PNP0C0A"))
            Name (_UID, 1)
            Name (_STA, 0x1F)
            Name (_BIX, Package () { 0, 0, 50000, 41000, 1, 15000, 5000, 1000, 321, 95000, 0xFFFFFFFF, 0xFFFFFFFF, 1000, 1000, 10, 10, "M2", "9", "LiP", "Some One" })
            Name (_BST, Package () { 1, 0xFFFFFFFF, 12345, 0xFFFFFFFF })
        }
        Device (LID0)
        {
            Name (_HID, EisaId ("PNP0C0D"))
            Method (_LID) { Return (!((NEWS () >> 3) & 1)) }
        }
    }
}
