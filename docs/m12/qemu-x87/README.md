# QEMU: 80 bitlik x87 yazması sayfa sınırında yanlış sayfaya gider

QEMU'nun TCG emülasyonunda (denenen: 11.2.0 ARM64 Mac'te, 10.2.1 x86-64 Linux'ta) `fstpt`, sayfa sınırını ilk 8 baytı içinde aşarsa kalan baytlar ikinci sayfaya değil, belleğin **fiziksel olarak bitişik** sayfasına yazılır. O sayfa başkasınındır. KVM'de (gerçek işlemci) hata yoktur.

Cookie'yi kullanmaz; değiştirilmemiş Linux 6.12'de gösterilir:

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o init . && echo init | cpio -o -H newc > i.cpio
```

```bash
qemu-system-x86_64 -M q35 -cpu max -accel tcg -m 512M -display none -serial stdio -no-reboot -kernel Image -initrd i.cpio -append "console=ttyS0 quiet panic=-1"
```

| | TCG 11.2.0 | TCG 10.2.1 | KVM |
|---|---|---|---|
| ilk sayfada 1–7 bayt | **yanlış** | **yanlış** | doğru |
| ilk sayfada 8–10 bayt | doğru | doğru | doğru |

musl, ondalık sayıları bu biçimde işler (0,1 = mantis `ccccccccccccd000`). Yığın adresi rastgele olduğundan yazma seyrek olarak sınıra denk gelir. Cookie'de boş sayfalar listeye ilk 8 baytlarıyla bağlı olduğu için, taşan 4 bayt (`cc cc cc cc`) boş bir sayfaya düşerse çekirdek bunu fark edip durur: `CR2` ya da yazmaçlarda `0x00000000cccccccc` görülür. Linux aynı durumda sessizce bozulur.

**M14'te yeniden doğrulandı (QEMU 10.2.1).** Canlı sistemde `env printf %.3f 0.1` ve büyük bir Go programı dönüşümlü çalıştırıldı; bir QEMU eklentisi sınırı aşan her `fstpt`'yi ve taşan baytların gideceği sayfayı yazdı. İki çökmenin ikisinde de bozulan boş sayfa bu listenin son satırındaydı:

```
fstpt va=7fffdb6b8ffc bytes in first page=4 first page pa=fcd5ffc spills into frame fcd6000     -> CR2 0xffffdead0fcd6000 (tanı çekirdeği)
fstpt va=7fffe59b9ffc bytes in first page=4 first page pa=120e1ffc spills into frame 120e2000   -> CR2 0xffffdead120e2000
```

Aynı program KVM'de 42.100 kez çalıştı, çökme olmadı.
