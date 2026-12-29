import json, sys, io, websocket, urllib.request
sys.stdout = io.TextIOWrapper(sys.stdout.buffer, encoding="utf-8", errors="replace")
pages = json.load(urllib.request.urlopen("http://localhost:9222/json"))
ws_url = [p["webSocketDebuggerUrl"] for p in pages if p["type"]=="page"][0]
ws = websocket.create_connection(ws_url, timeout=15, suppress_origin=True)
expr = sys.argv[1]
ws.send(json.dumps({"id":1,"method":"Runtime.evaluate",
    "params":{"expression":expr,"returnByValue":True,"awaitPromise":True}}))
while True:
    r = json.loads(ws.recv())
    if r.get("id")==1:
        res = r.get("result",{})
        if "exceptionDetails" in res:
            print("JS-ERR:", json.dumps(res["exceptionDetails"])[:400])
        else:
            print(res.get("result",{}).get("value"))
        break
ws.close()
