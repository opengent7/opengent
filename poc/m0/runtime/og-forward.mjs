// M0 PoC：沙箱内转发器（模拟 Runtime Agent 的隧道入口）。监听 0.0.0.0:<port>，转发到沙箱内 127.0.0.1:<target>。
// 正式实现由 Go 编写的 Runtime Agent 承担，并要求 mTLS；这里只验证 gVisor 网络栈下的连通性。
import net from "node:net";
const [listenPort, targetPort] = [Number(process.argv[2] ?? 8080), Number(process.argv[3] ?? 3773)];
net.createServer((client) => {
  const upstream = net.connect(targetPort, "127.0.0.1");
  client.pipe(upstream).pipe(client);
  const close = () => { client.destroy(); upstream.destroy(); };
  client.on("error", close); upstream.on("error", close);
}).listen(listenPort, "0.0.0.0", () => console.log(`og-forward 0.0.0.0:${listenPort} -> 127.0.0.1:${targetPort}`));
