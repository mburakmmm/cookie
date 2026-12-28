# Cookie OS'yi Acer Swift 3'e (SF314-42) kurma

Bu, Cookie OS'nin gerçek bir bilgisayardaki **ilk** denemesidir. Sürücüler şimdiye kadar yalnızca QEMU'da sınandı. Kurulumdan önce canlı sistem bellekten çalışır ve diske dokunmaz; önce orada bak, sonra kur.

**Kurulum, diskteki her şeyi siler: Windows, dosyalar, kurtarma bölümü.** Geri dönüş yalnızca Windows'u USB'den yeniden kurmakla olur.

## Ne çalışır, ne çalışmaz

| Çalışması beklenen | Henüz yok |
|---|---|
| Ekran (firmware'in çözünürlüğünde), klavye, USB fare, USB bellek | **Wi-Fi** ve Bluetooth |
| NVMe disk, kurulum, diskten açılış | **Dokunmatik yüzey**: USB fare şart |
| CDC ECM/NCM destekleyen USB ağ adaptörü | Ses, uyku, pil göstergesi, ekran parlaklığı, HDMI'dan ikinci ekran |

Ağ yoksa App Store ve güncellemeler çalışmaz. Android telefonun USB paylaşımı çoğunlukla RNDIS kullanır, o da desteklenmez.

## Hazırlık

- En az 1 GB'lık bir USB bellek. **İçindekiler silinecek.**
- USB fare ve şarj aleti.
- Windows'ta saklamak istediğin dosyaların yedeği.
- Windows'a dönmek istersen, başka bir bellekte Windows kurulum medyası.
- Yalnızca denemek ve Windows'u bir süre daha tutmak istersen BitLocker kurtarma anahtarı: Secure Boot'u kapatınca Windows bunu sorabilir (`https://aka.ms/myrecoverykey`).

## 1. USB belleği hazırla (Mac'te)

Belleği tak, adını bul:

```bash
diskutil list external
```

Listede belleğin boyutuna uyan satır `/dev/disk4` gibi bir addır. **Boyutu kontrol et: yanlış ad başka bir diski siler.** Aşağıda `diskN` yerine onu yaz:

```bash
diskutil unmountDisk /dev/diskN
```

```bash
sudo dd if="$HOME/Documents/cookie-os/build/acer/cookie-os-acer.iso" of=/dev/rdiskN bs=1m
```

```bash
diskutil eject /dev/diskN
```

Mac “disk okunamıyor” derse **Yoksay**'ı seç, biçimlendirme.

**Windows'ta (Rufus):** *Aygıt*: USB bellek (boyutunu kontrol et). *SEÇ*: `cookie-os-acer.iso`. *BAŞLAT*'a bas; Rufus sorunca **DD Yansıması kipinde yaz** seçeneğini işaretle. ISO kipi kullanılmaz. Bitince Windows “biçimlendirin” derse **İptal** de.

## 2. Firmware ayarları (Acer)

1. Bilgisayarı kapat, aç ve logo görünürken **F2**'ye bas.
2. **Main → F12 Boot Menu**: *Enabled*.
3. **Boot → Secure Boot**: *Disabled*. Satır soluksa önce **Security → Set Supervisor Password** ile bir parola koy. **Bu parolayı not et**, unutulursa ayarlara girilemez.
4. **F10** ile kaydet.

Menü adları firmware sürümüne göre değişebilir.

## 3. Canlı sistemi aç, henüz kurma

1. USB belleği ve fareyi tak. Aç, logo görünürken **F12**'ye bas, USB belleği seç.
2. Ekranda çekirdeğin satırları akar, sonra masaüstü ve kurulum sihirbazı açılır.
3. Şunlara bak:
   - Ekran düzgün, klavye yazıyor, fare hareket ediyor.
   - Sihirbazda *Keyboard and time*, sonra *Where to install it* sayfasına geç. NVMe diskin **adı ve boyutu** görünmeli, altında *Inside this computer, protected from writing* yazmalı.
4. Sol alttaki kurabiye simgesinden Terminal'i aç, `dmesg` yaz ve çıktının fotoğrafını çek. Sürücüsü olmayan aygıtlar `NO DRIVER` diye geçer; bir sorun olursa bunlar gerekir.

**Install**'a basmadığın sürece iç diske yazılmaz. Güç düğmesi bilgisayarı kapatır; kapatmazsa düğmeyi 10 saniye basılı tut.

**Disk görünmüyorsa, klavye ya da fare çalışmıyorsa kurma**, fotoğrafları gönder.

## 4. Kur

1. *Where to install it*: NVMe diski seç. USB belleği seçme.
2. *Who will use it*: ad, kullanıcı adı ve en az 8 karakterlik parola. Bu parola `root`'un da parolasıdır.
3. *Is all of this right?*: Disk adını bir kez daha oku.
4. **Allow writing to this disk, which is inside the computer** anahtarını aç.
5. Alana `erase` yaz ve **Install**'a bas. **Silme burada başlar, geri alınamaz.**
6. Bitene kadar kapatma. *Cookie OS is installed* yazınca yeniden başlat ve USB belleği çıkar.

Bilgisayar yine USB'den ya da hiç açılmazsa F12 menüsünden iç diski seç.

## Bir şey ters giderse

| Belirti | Yap |
|---|---|
| F12'de USB görünmüyor | Belleği başka porta tak; Secure Boot kapalı mı bak; belleği yeniden yaz |
| Ekran siyah kalıyor, hiç yazı yok | 1 dakika bekle, 10 saniye güç düğmesi. Açılış programının hataları henüz ekrana yazılmıyor, yani siyah ekran da bir sonuçtur: nerede kaldığını not et |
| Yazılar akıp duruyor | Son ekranın fotoğrafını çek, 10 saniye güç düğmesi |
| `FATAL` ya da `panic` | Ekrandaki her şeyin fotoğrafını çek |
| Çalışırken donuyor | 10 saniye güç düğmesi. Bu bilgisayarda çekirdeği kendiliğinden yeniden başlatacak bekçi (watchdog) yok |
| Kurulumdan sonra açılmıyor | USB'den canlı sistemi aç; kurulumu yineleyebilirsin |
