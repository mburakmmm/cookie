// A laptop as firmware describes them: an EC with the battery's numbers, a
// charger, a lid, a power button. Made for the test (iasl -p laptop laptop.asl).
DefinitionBlock ("", "DSDT", 1, "COOKIE", "LAPTOP", 1)
{
    Name (OSYS, 0)
    Name (SEEN, 0)
    Device (\_SB.PCI0)
    {
        Name (_HID, EisaId ("PNP0A08"))
        Name (_CID, EisaId ("PNP0A03"))
        Name (_BBN, 0)
        Method (_INI) { If (_OSI ("Windows 2015")) { OSYS = 2015 } If (_OSI ("Linux")) { OSYS = 1 } }
        Device (LPC0)
        {
            Name (_ADR, 0x00140003)
            OperationRegion (CFG0, PCI_Config, 0, 0x10)
            Field (CFG0, DWordAcc, NoLock, Preserve) { VEND, 16, DEVI, 16 }
            Device (EC0)
            {
                Name (_HID, EisaId ("PNP0C09"))
                Name (_GLK, 1)
                Name (OKEC, 0)
                Name (_CRS, ResourceTemplate () { IO (Decode16, 0x62, 0x62, 0, 1) IO (Decode16, 0x66, 0x66, 0, 1) })
                Method (_REG, 2) { If (Arg0 == 3) { OKEC = Arg1 } }
                OperationRegion (ERAM, EmbeddedControl, 0, 0xFF)
                Field (ERAM, ByteAcc, Lock, Preserve)
                {
                    Offset (0x10), ADPT, 1, BATP, 1, LIDF, 1,
                    Offset (0x20), BST0, 8, BAC0, 16, BRC0, 16, BPV0, 16, BDC0, 16, BFC0, 16,
                    Offset (0x40), BNAM, 64, LCDL, 8
                }
                Method (_Q22) { Notify (BAT1, 0x80) }
                Method (_Q23) { Notify (BAT1, 0x81) Notify (ACAD, 0x80) }
                Method (_Q15) { Notify (LID0, 0x80) }
                Method (_Q30) { Notify (\_SB.PWRB, 0x80) SEEN++ }
                Method (_Q31) { LCDL = LCDL + 5 }
            }
            Device (BAT1)
            {
                Name (_HID, EisaId ("PNP0C0A"))
                Name (_UID, 0)
                Method (_STA) { If (^^EC0.OKEC && ^^EC0.BATP) { Return (0x1F) } Return (0x0F) }
                Method (_BIF)
                {
                    Name (P, Package () { 1, 0, 0, 1, 11550, 300, 100, 10, 10, "", "00123", "Li-ion", "Nobody" })
                    P [1] = ^^EC0.BDC0
                    P [2] = ^^EC0.BFC0
                    P [9] = ToString (^^EC0.BNAM)
                    Return (P)
                }
                Method (_BST)
                {
                    Name (P, Package () { 0, Ones, Ones, 0 })
                    P [0] = ^^EC0.BST0
                    Local0 = ^^EC0.BAC0
                    If (Local0 & 0x8000) { Local0 = 0x10000 - Local0 }
                    P [1] = Local0
                    P [2] = ^^EC0.BRC0
                    P [3] = ^^EC0.BPV0
                    Return (P)
                }
            }
            Device (ACAD) { Name (_HID, "ACPI0003") Method (_PSR) { Return (^^EC0.ADPT) } }
            Device (LID0) { Name (_HID, EisaId ("PNP0C0D")) Method (_LID) { Return (!^^EC0.LIDF) } }
            Device (GONE) { Name (_HID, EisaId ("PNP0C0A")) Name (_STA, 0) Method (_INI) { SEEN = 100 } }
        }
    }
    Device (\_SB.PWRB) { Name (_HID, EisaId ("PNP0C0C")) Name (_STA, 0x0B) }
}
