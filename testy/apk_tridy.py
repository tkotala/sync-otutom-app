#!/usr/bin/env python3
"""apk_tridy.py <apk> <android.jar>: každá třída, na kterou kód v APK odkazuje, musí být v APK nebo v systému.
Hlídá zapomenutou závislost knihovny: sestavení projde, ale aplikace spadne, až na ni dojde."""
import re, struct, sys, zipfile

# Odkazy jen v částech, které aplikace nevolá: varianty pro AndroidX Fragment a Activity, značky překladače
# a kotlinx.coroutines.debug.AgentPremain (ladicí agent jen pro Javu na počítači; nikdo jiný na ty třídy neodkazuje).
NEVADI = re.compile(r'androidx/(fragment|activity|appcompat|window)/|dalvik/annotation/|java/lang/instrument/(ClassFileTransformer|Instrumentation);|sun/misc/Signal(Handler)?;')

def dex(b):
    n_str, o_str, n_typ, o_typ = struct.unpack_from('<4I', b, 56)
    n_cls, o_cls = struct.unpack_from('<2I', b, 96)
    def text(i):
        p, = struct.unpack_from('<I', b, o_str + 4 * i)
        while b[p] & 0x80: p += 1
        return b[p + 1:b.index(0, p + 1)].decode('utf-8', 'replace')
    typ = [text(struct.unpack_from('<I', b, o_typ + 4 * i)[0]) for i in range(n_typ)]
    return set(typ), {typ[struct.unpack_from('<I', b, o_cls + 32 * i)[0]] for i in range(n_cls)}

odkazy, tridy = set(), set()
with zipfile.ZipFile(sys.argv[1]) as z:
    for n in z.namelist():
        if re.fullmatch(r'classes\d*\.dex', n):
            o, t = dex(z.read(n)); odkazy |= o; tridy |= t
with zipfile.ZipFile(sys.argv[2]) as z:
    system = {'L' + n[:-6] + ';' for n in z.namelist() if n.endswith('.class')}
chybi = {t for t in (o.lstrip('[') for o in odkazy) if t.startswith('L') and t not in tridy and t not in system}
print(len(tridy), 'tříd v APK, chybí:', len(chybi))
for t in sorted(chybi): print(' ', t, '(nevadí)' if NEVADI.search(t) else 'CHYBÍ')
sys.exit(any(not NEVADI.search(t) for t in chybi))
