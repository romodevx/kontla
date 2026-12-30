# Imágenes para las tiendas — Kontla

Todo lo que piden Apple (App Store) y Google (Play Store) para publicar la app.
Las pantallas son **de la app real**, con **datos inventados**: los nombres, los RFC y
los montos son ficticios.

Para volver a generar todo, por ejemplo si cambia una pantalla o un texto:

```bash
bash store-assets/build.sh
```

Crea las imágenes y deja `store-assets/kontla-store-assets.zip` con todo el paquete. El zip
no se sube al repositorio, porque siempre se puede regenerar.

Specs revisadas en las páginas oficiales el 29 dic 2026.

## Apple — App Store Connect

| Qué subes | Archivo | Dónde va |
|---|---|---|
| Ícono de la app | `apple/icon/app-store-icon-1024.png` (1024×1024, sin transparencia) | Ya va dentro de la app (Xcode lo toma del proyecto). Guárdalo como referencia. |
| Capturas iPhone 6.1" | `apple/iphone-6.1/01…06.jpg` (1206×2622) | App Store → tu versión → "Vista previa y capturas de pantalla" → iPhone. **Es el tamaño que Apple pide hoy como obligatorio.** |
| Capturas iPhone 6.9" | `apple/iphone-6.9/*.jpg` (1320×2868) | Mismo lugar, pestaña 6.9". Opcional: si no las subes, Apple usa las de 6.5". |
| Capturas iPhone 6.5" | `apple/iphone-6.5/*.jpg` (1284×2778) | Mismo lugar, pestaña 6.5". Opcional. |
| Capturas iPad 13" | `apple/ipad-13/*.jpg` (2064×2752) | **Solo si la app se publica también para iPad.** Hoy el proyecto dice iPhone + iPad. Si lanzamos solo iPhone, no se suben. |

Reglas de Apple: de 1 a 10 capturas por tamaño, en JPG o PNG, sin transparencia. El video de
vista previa es opcional y no lo incluimos.

## Google — Play Console

| Qué subes | Archivo | Dónde va |
|---|---|---|
| Ícono de la tienda | `google-play/icon/play-icon-512.png` (512×512, menos de 1 MB) | Presencia en la tienda → Ficha principal → Ícono de la app |
| Imagen destacada (obligatoria) | `google-play/feature-graphic-1024x500.jpg` (1024×500, sin transparencia) | Misma ficha → Imagen destacada |
| Capturas de teléfono | `google-play/phone/01…06.jpg` (1080×1920) | Misma ficha → Capturas de pantalla del teléfono |

Reglas de Google: de 2 a 8 capturas, JPG o PNG sin transparencia, máximo 8 MB cada una.
Con 4 o más de al menos 1080 px, la app puede salir en las recomendaciones de Google. Las
capturas de tablet son opcionales y no las incluimos.

## Las 6 capturas

1. **Inicio**: "Sabe cuánto pagarás de impuestos este mes"
2. **Escanear factura**: "Toma foto a tu factura y se llena sola"
3. **¿Es deducible?**: "Pregunta si un gasto es deducible"
4. **Movimientos**: "Tus ingresos y gastos en un solo lugar"
5. **Cómo se calcula**: "Mira de dónde sale cada peso"
6. **Anual**: "Mira tus impuestos de todo el año"

Los textos no prometen nada que la app no haga. Por ejemplo, la app **no** presenta la
declaración anual, y Apple rechaza las capturas engañosas.

## Pantalla de arranque e íconos dentro de la app

Ya están aplicados al proyecto, no se suben a ninguna tienda:

- `splash/preview-light.png` y `splash/preview-dark.png` muestran cómo se ve la pantalla de arranque:
  la K a color sobre fondo claro, o la K blanca sobre fondo oscuro. Es igual a la pantalla de
  carga de la app, así que no hay "parpadeo".
- **iPhone**: `ios/Runner/Assets.xcassets/LaunchImage.imageset`, con versión clara y oscura, y el
  color de fondo `LaunchBackground`.
- **Android**: ícono adaptable que se ajusta a la forma de cada teléfono y al modo de colores
  del sistema en Android 13 o superior. Pantalla de arranque de Android 12 o superior, y la de
  versiones anteriores.

## Pantallas sin marco

`raw/iphone` y `raw/ipad` traen las pantallas solas, sin teléfono ni texto, para la página web,
redes o prensa.
