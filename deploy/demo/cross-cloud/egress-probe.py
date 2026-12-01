import argparse
import socket
import ssl
import urllib.error
import urllib.request


parser = argparse.ArgumentParser()
parser.add_argument("ca")
parser.add_argument("denied_ip")
parser.add_argument("--control", action="store_true")
args = parser.parse_args()
tls = ssl.create_default_context(cafile=args.ca)
suffix = ".demo-egress.svc.cluster.local"


def https(marker):
    with urllib.request.urlopen(
        "https://" + marker + suffix + ":8443/", timeout=5, context=tls
    ) as response:
        assert response.status == 200
        assert response.read().decode().strip() == marker
    print(marker + " HTTPS 200", flush=True)


https("allowed")
if args.control:
    https("denied")
else:
    try:
        https("denied")
    except urllib.error.URLError as error:
        if not isinstance(error.reason, (TimeoutError, socket.gaierror, ConnectionError)):
            raise
        print("denied HTTPS blocked (" + type(error.reason).__name__ + ")", flush=True)
    else:
        raise SystemExit("Policy failure: the denied HTTPS endpoint was reachable")

    # DNS filtering alone is insufficient. Try the already known service IP.
    try:
        with socket.create_connection((args.denied_ip, 8443), timeout=4):
            pass
    except (TimeoutError, ConnectionError) as error:
        print("denied IP TCP blocked (" + type(error).__name__ + ")", flush=True)
    else:
        raise SystemExit("Policy failure: direct access to the denied IP succeeded")
    https("allowed")
