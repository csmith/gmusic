pkgname=gmusic
pkgver=0
pkgrel=1
pkgdesc='Navidrome music player'
arch=('x86_64')
url='https://git.yak-wall.ts.net/public/gmusic'
license=('CC0-1.0')
depends=('glibc' 'hicolor-icon-theme' 'libglvnd' 'libx11' 'libxcursor' 'libxfixes'
         'libxkbcommon' 'libxkbcommon-x11' 'mpv' 'wayland')
makedepends=('git' 'go' 'vulkan-headers')

pkgver() {
  cd "$startdir"
  if tag=$(git describe --long --tags --abbrev=7 2>/dev/null); then
    sed 's/^v//;s/\([^-]*-g\)/r\1/;s/-/./g' <<< "$tag"
  else
    printf '0.r%s.g%s' "$(git rev-list --count HEAD)" "$(git rev-parse --short=7 HEAD)"
  fi
}

build() {
  cd "$startdir"
  export CGO_CPPFLAGS="$CPPFLAGS" CGO_CFLAGS="$CFLAGS" CGO_CXXFLAGS="$CXXFLAGS" CGO_LDFLAGS="$LDFLAGS"
  export GOFLAGS='-buildmode=pie -trimpath -mod=readonly -modcacherw'
  make build
}

package() {
  cd "$startdir"
  install -Dm755 gmusic "$pkgdir/usr/bin/gmusic"
  install -Dm644 assets/com.chameth.gmusic.svg "$pkgdir/usr/share/icons/hicolor/scalable/apps/com.chameth.gmusic.svg"
  install -Dm644 assets/com.chameth.gmusic.desktop "$pkgdir/usr/share/applications/com.chameth.gmusic.desktop"
}
