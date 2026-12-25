"""Zkušební server SMB2 (impacket): smb.py <port> <adresář>; sdílení „data“, jméno „já“, heslo „tajné heslo“."""
import sys
from impacket import smb3structs, smbserver
from impacket.ntlm import compute_lmhash, compute_nthash


def norma(f):
    """Impacket u chyb čtení a přihlášení neposílá chybovou odpověď podle normy, skutečné servery ano."""
    def g(*a):
        out, packets, code = f(*a)
        bad = code & 0xC0000000 == 0xC0000000 and code != 0xC0000016
        return ([smb3structs.SMB2Error()] if bad else out), packets, code
    return staticmethod(g)


for name, f in list(vars(smbserver.SMB2Commands).items()):
    if isinstance(f, staticmethod) and name.startswith("smb2"): setattr(smbserver.SMB2Commands, name, norma(f.__func__))
s = smbserver.SimpleSMBServer(listenAddress="127.0.0.1", listenPort=int(sys.argv[1]))
s.addShare("data", sys.argv[2])
s.addCredential("já", 0, compute_lmhash(""), compute_nthash("tajné heslo"))
s.setSMB2Support(True)
print("připraven", flush=True)
s.start()
