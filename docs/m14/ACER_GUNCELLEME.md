# Acer'ı USB bellekten güncelleme

Yeniden kurulum gerekmez: hesabın, dosyaların ve ayarların yerinde kalır. Paketler ağdan gelenlerle aynı imzayı taşır, copkg her zamanki gibi denetler.

## Belleği hazırla (Windows)

- **Kolay yol:** belleği FAT32 biçimlendir (exFAT ve NTFS olmaz), `cookie-updates` klasörünü ve `update.sh` dosyasını en üst dizine kopyala.
- **Ya da** `.img` dosyasını Rufus ile yaz.

## İlk kez (0.1.8'den 0.1.9'a)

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
