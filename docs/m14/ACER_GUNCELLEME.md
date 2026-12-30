# Acer'ı USB bellekten güncelleme

> **0.1.9 ya da 0.1.10 çekirdekli Acer'da aşağıdaki adımlar çalışmaz** (2026-12-30'da görüldü): `su` doğru parolayı da reddediyor ve çekirdek UEFI açılış değişkenlerine ulaşamıyor. 0.1.11 ağ üzerinden, App Store'dan kurulur:
>
> 1. App Store → Updates → **Update all**. Bitince yeniden başlat.
> 2. App Store → Updates → **Cookie Kernel** satırında **Update**. Uyarıyı oku, parolanı yaz, yeniden başlat.
>
> Bu ilk geçişte deneme açılışı yoktur: yeni çekirdek açılmazsa eskisi, başka bir sistemin olduğu bellekle geri konur (EFI bölümünde `EFI/BOOT/BEFORE.EFI`, adı `BOOTX64.EFI` yapılır). QEMU'da ve 2026-12-30'da Acer'da 0.1.9'dan 0.1.11'e denendi: ikisinde de açıldı. Acer'da çekirdek artık UEFI değişkenlerini görüyor (111 tane); bundan sonraki güncellemenin deneme açılışı orada henüz denenmedi.

Yeniden kurulum gerekmez: hesabın, dosyaların ve ayarların yerinde kalır. Paketler ağdan gelenlerle aynı imzayı taşır, copkg her zamanki gibi denetler.

## Belleği hazırla (Windows)

- **Kolay yol:** belleği FAT32 biçimlendir (exFAT ve NTFS olmaz), `cookie-updates` klasörünü ve `update.sh` dosyasını en üst dizine kopyala.
- **Ya da** `.img` dosyasını Rufus ile yaz.

## İlk kez (0.1.8'den 0.1.10'a)

Kurulu sürümde "From USB stick" düğmesi henüz yok, bu yüzden bir kez Terminal gerekir. Belleği tak, **Windows tuşu + T** ile Terminal'i aç:

```sh
su
```

Parolan, kurulumda seçtiğin paroladır; yazarken görünmez. Sonra:

```sh
mount -t vfat -o ro /dev/sda1 /mnt
```

```sh
sh /mnt/update.sh
```

`Done` yazınca:

```sh
umount /mnt
```

```sh
svc reboot
```

Sonraki sürümlerde masaüstü belleği kendisi bağlar ve `mount` "busy" der. O zaman `mount` ile `umount` gerekmez: `sh /run/media/*/*/update.sh` yaz.

`mount` hata verirse `cat /proc/partitions` yaz: bellek `sda1` yerine başka adla (`sdb1`, bölümsüzse `sda`) görünebilir.

## Sonrakiler

App Store → **Updates** → **From USB stick**. Önce **Cookie Kernel** altındaki **Update**, sonra **Update all**; en son yeniden başlat. Bellek o zamana kadar takılı kalsın.

## Saat

Settings → **Date and time** → **Correct that** → **Set the clock** → parolan.

## Yeni çekirdek açılmazsa

Yeni çekirdek yalnızca bir kez denenir. Bu bilgisayarda donmayı fark edecek bekçi (watchdog) yok: ekran takılırsa güç düğmesini 10 saniye basılı tut, sonraki açılışta eski çekirdek gelir.

## 0.1.10'da denenecekler

Her satırın yanına oldu, olmadı ya da yok yazmak yeter. Ağ adı ve parola yazma.

1. **Açılış:** Ayarlar → Hakkında'da çekirdek 0.1.10 yazıyor mu? Giriş, hesap ve dosyalar yerinde mi?
2. **Wi-Fi:** App Store'dan `firmware-intel-wifi` kurulu mu (güncellemeyle gelmezse Kurulu → Sistemin parçaları)? Yeniden başlatınca kontrol merkezinde Wi-Fi çıkıyor mu? Ağa bağlan, bir sayfa ya da güncelleme indir, kapat ve yeniden aç, bilgisayarı yeniden başlat: kendiliğinden bağlanıyor mu?
3. **Dokunmatik yüzey:** hareket, dokunarak tıklama, iki parmakla kaydırma, sürükleme. Terminal'de `dmesg | grep -i touchpad` ne diyor (kesme geliyor mu)?
4. **USB bellek (FAT32):** bildirim çıkıyor mu, Dosyalar'da açılıyor mu, kontrol merkezinden çıkarılabiliyor mu?
5. **Dil:** Ayarlar → Dil ve klavye → Türkçe. Kesilen ya da İngilizce kalan metin var mı?
6. **Stil:** Klasik ve Modern, açık ve koyu.
7. **Kilit:** Super+L; yanlış ve doğru parola. Bir de 5 dakika dokunmadan bekle.
8. **Saat ve takvim:** saat doğru mu, saate tıklayınca takvim ve bildirimler açılıyor mu?
9. **Dosyalar:** ızgara görünüm, çift tık.
10. **Kapatma:** yeniden başlatma, kapatma ve güç düğmesi.
11. **Ses:** Müzik'te bir dosya çal: hoparlör, kulaklık, ses tuşları. Kulaklığı takıp çıkarınca ses yer değiştiriyor mu? Ayarlar'da mikrofon düzeyi oynuyor mu?
12. **Pil:** kontrol merkezindeki yüzde doğru mu; şarj kablosunu takıp çıkarınca değişiyor mu?
13. **Parlaklık:** tuşlar ve kontrol merkezindeki sürgü. En düşükte ekran tümüyle kararmamalı.
14. **Uyku:** açık bir belgeyi kaydet, menüden uyut; bir tuşla uyanıyor mu? Kapağı kapatıp aç. Uyanınca Wi-Fi yeniden bağlanıyor mu?
15. **Bluetooth:** App Store'dan `firmware-intel-bluetooth` kurulu mu? Klavye ya da fare, sonra kulaklık eşleştir; yeniden başlatınca kendiliğinden bağlanıyor mu?
16. **Yeni uygulamalar (App Store'dan):** Sistem İzleyici, Takvim, Arşiv, PDF, Müzik, Video. Her birini aç, bir dosyayla dene.
17. **exFAT bellek:** 32 GB'tan büyük bir bellek varsa bir dosya kopyala, çıkar, başka bilgisayarda aç. Biçimlendirme belleğin içindekileri siler; yalnız boş bir bellekle dene.
18. **Uzun açık kalma:** bilgisayarı en az iki saat açık bırak. 0.1.8 55 dakikada duruyordu; 0.1.10 durmamalı.

11–17 gerçek makinede ilk kez denenecek. Bir şey takılırsa numarasını ve ekranda ne kaldığını yazman yeter.
