#!/usr/bin/env python3
"""Render shareable PNG/SVG latency evidence; no device or network access."""
import argparse
import json
from pathlib import Path
import statistics

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib import font_manager
from matplotlib.patches import FancyBboxPatch, Patch

FONT = "/System/Library/Fonts/STHeiti Light.ttc"
font_manager.fontManager.addfont(FONT)
plt.rcParams.update({"font.family": font_manager.FontProperties(fname=FONT).get_name(),
                     "font.size": 12, "axes.unicode_minus": False,
                     "svg.fonttype": "path", "savefig.facecolor": "white"})
INK, MUTED, GRID = "#183044", "#566573", "#DFE5E9"
COLORS = ["#387DA8", "#D9A02C", "#7460A7", "#349082"]
RED = "#B65348"


def save(fig, root, stem):
    for ext in ("png", "svg"):
        fig.savefig(root / (stem + "." + ext), dpi=170, bbox_inches="tight")
    plt.close(fig)


def flow(root, data):
    fig = plt.figure(figsize=(14, 11))
    fig.text(.055, .965, "小智 × Impo｜两条链路，两个计时起点", fontsize=22, color=INK)
    fig.text(.055, .932, "固件 0.1.4 · 2026-11-03 · 机器耗时按同一次启动的设备时钟计算", color=MUTED)
    ax = fig.add_axes([.035, .10, .93, .80])
    ax.set(xlim=(0, 14), ylim=(-.4, 9.7)); ax.axis("off")
    def node(x, y, text, kind="device"):
        fill = {"device":"#EDF5FA", "cloud":"#F4F0FA", "missing":"#F3F4F5", "human":"#EAF5EE"}[kind]
        ax.add_patch(FancyBboxPatch((x, y), 6.05, .61, boxstyle="round,pad=0.03,rounding_size=.08", facecolor=fill, edgecolor=GRID, linewidth=.8))
        ax.text(x+.18, y+.305, text, va="center", fontsize=12, color=INK)
    def arrow(x, y, text=""):
        ax.annotate("", xy=(x+3, y-.21), xytext=(x+3, y-.02), arrowprops={"arrowstyle":"->", "color":MUTED, "lw":1})
        if text: ax.text(x+3.2,y-.12,text,fontsize=10.5,color=MUTED,va="center")
    ax.text(.2, 9.35, "A · 手机 Impo → 设备播报", fontsize=16, color=INK)
    ax.text(.2, 8.97, "本次补测：15:34 · 小智独立会话", color=MUTED)
    left = [("手机点击发送｜人工秒表开始", "human"),
            ("Impo 处理、生成内容 / 调用工具｜分段未测", "cloud"),
            ("Gateway 下发 speaker.say｜发出时间缺失", "missing"),
            ("设备收到命令｜设备端计时起点 t = 0", "device"),
            ("设备发起云端 TTS｜t = 0.006 秒", "device"),
            ("WAV 到达设备｜t = 3.452 秒", "device"),
            ("实际听到声音｜手机发送后约 14 秒", "human")]
    for i,(txt,kind) in enumerate(left):
        y=8.05-i*1.02;node(.2,y,txt,kind)
        if i<len(left)-1:arrow(.2,y)
    ax.text(.3,.40,"手机 → 实际出声：人工约 14 秒\n扣除 3.452 秒后，约 10.5 秒尚未拆分",fontsize=12,color=INK,va="bottom")
    fresh = next(t for t in data["turns"] if t["request_id"]=="impo-0bde2927-50417732")
    zero=fresh["release_ms"]
    val=lambda k:f"{(fresh[k]-zero)/1000:.3f}"
    ax.text(7.4, 9.35, "B · 设备按键提问 → Impo → 设备", fontsize=16,color=INK)
    ax.text(7.4,8.97,"本次补测：15:31 · 松键为 t=0",color=MUTED)
    right=[("松开 BOOT｜t = 0.000 秒","device"),
           (f"录音收尾进入发送队列｜t = {val('enqueue_ms')} 秒","device"),
           (f"设备收到输入 ACK｜t = {val('ack_ms')} 秒","cloud"),
           (f"首次回复文本到达｜t ≈ {val('first_text_derived_ms')} 秒","cloud"),
           (f"文本完成 {val('text_done_ms')} 秒 / TTS {val('tts_request_ms')} 秒","cloud"),
           (f"首批 PCM 进入播放循环｜t = {val('first_play_loop_pcm_ms')} 秒","device"),
           ("用户听到“五”｜约 9 秒，人工秒表","human")]
    for i,(txt,kind) in enumerate(right):
        y=8.05-i*1.02;node(7.4,y,txt,kind)
        if i<len(right)-1:arrow(7.4,y)
    ax.text(7.5,.40,"屏幕约 5 秒显示“五”（用户观察）\n机器首次文本 5.479 秒；人工听测约 9 秒",fontsize=12,color=INK,va="bottom")
    fig.text(.055,.065,"左侧剩余约 10.5 秒包含命令到达前、WAV 到达后的等待与人工误差，不能全归为模型耗时。",fontsize=11,color=MUTED)
    fig.text(.055,.035,"首次文本由 SDK 相对标记校正到物理松键，约毫秒级取整；I²S / PCM 标记不等于声学首音。",fontsize=11,color=MUTED)
    save(fig,root,"01-chat-paths")


def comparisons(root,data):
    turns=[t for t in data["turns"] if "release_ms" in t]
    labels=[]
    for t in turns:
        time=t.get("wall_capture_approx","")[11:16]
        kind="打断后" if t["kind"]=="interrupt" else "普通输入"
        if t.get("error")=="IMPO DIDN'T TAKE IT":kind="短输入 / 422"
        if t["request_id"]=="impo-0bde2927-50417732":kind="补测 / 听到“五”"
        labels.append(time+"  "+kind)
    fig,ax=plt.subplots(figsize=(14,max(6.8,.74*len(turns)+2)))
    fig.subplots_adjust(left=.23,right=.95,top=.76,bottom=.17)
    fig.suptitle("松键后，时间花在哪里？",x=.07,ha="left",fontsize=22,color=INK,y=.96)
    fig.text(.07,.90,"按日志阶段拆分 · 首批 PCM 进入播放循环 / 失败终态 · 非声学首音",color=MUTED)
    phase=[("release_to_enqueue","录音收尾 / 入队"),("enqueue_to_ack","等输入确认"),
           ("ack_to_text_done","确认后等完整文本"),("text_done_to_pcm","完整文本后等首批音频")]
    maximum=max(t["durations_seconds"].get("release_to_pcm") or t["durations_seconds"].get("release_to_failure") or 0 for t in turns)
    for y,t in enumerate(turns):
        left=0
        for (key,name),color in zip(phase,COLORS):
            value=t["durations_seconds"].get(key)
            if value is None:continue
            ax.barh(y,value,left=left,height=.51,color=color)
            if value>=3:ax.text(left+value/2,y,f"{value:.2f}",ha="center",va="center",color="white",fontsize=10.5)
            left+=value
        fail=t["durations_seconds"].get("release_to_failure")
        if fail is not None:
            duration=max(0,fail-left)
            ax.barh(y,duration,left=left,height=.51,color="#F1D9D6",hatch="///",edgecolor=RED,linewidth=0)
            if duration>=10:ax.text(left+duration/2,y,"未收到输入确认 / 等待至超时",ha="center",va="center",fontsize=11,color=RED)
            end=fail;label=f"{end:.3f} 秒 · 失败"
        else:
            end=t["durations_seconds"].get("release_to_pcm",left);label=f"{end:.3f} 秒"
        if t["request_id"]=="impo-0bde2927-50417732":label+="；实听约 9 秒"
        ax.text(end+.65,y,label,va="center",fontsize=11,color=RED if fail else INK)
    ax.set_yticks(range(len(turns)),labels)
    ax.invert_yaxis();ax.set_xlim(0,maximum+14)
    ax.set_xlabel("自松开 BOOT 起的经过时间（秒）",labelpad=12,color=INK)
    ax.set_ylabel("样本（本地时间 / 场景）",labelpad=16,color=INK)
    ax.grid(axis="x",color=GRID,linewidth=.7);ax.set_axisbelow(True)
    for spine in ax.spines.values():spine.set_color(GRID)
    handles=[Patch(facecolor=c,label=n) for (_,n),c in zip(phase,COLORS)]
    handles.append(Patch(facecolor="#F1D9D6",hatch="///",edgecolor=RED,label="失败前等待"))
    fig.legend(handles=handles,loc="upper left",bbox_to_anchor=(.065,.865),ncol=3,frameon=False,fontsize=11)
    good=[t["durations_seconds"]["release_to_pcm"] for t in turns if t["kind"]=="ordinary" and t["durations_seconds"].get("release_to_pcm") is not None]
    fig.text(.07,.065,f"普通输入取得首批PCM的样本 n={len(good)}：{min(good):.3f}–{max(good):.3f} 秒，中位数 {statistics.median(good):.3f} 秒。内容不同，非受控基准。",fontsize=11,color=MUTED)
    fig.text(.07,.03,"缺失阶段未按零填充；超时和 422 不算成功首音。开机未联网的输入失败单独保留，未混入上图。",fontsize=11,color=MUTED)
    save(fig,root,"02-latency-comparison")


def detailed(root,data):
    t=next(t for t in data["turns"] if t["request_id"]=="impo-0bde2927-50417732")
    zero=t["release_ms"]
    points=[zero,t["enqueue_ms"],t["ack_ms"],t["first_text_derived_ms"],t["text_done_ms"],t["tts_request_ms"],t["first_audio_bytes_derived_ms"],t["first_decode_pcm_derived_ms"],t["first_play_loop_pcm_ms"]]
    labels=["录音收尾 → 入队","入队 → 收到输入 ACK","ACK → 首次文本","首次文本 → 文本完成","文本完成 → 请求 TTS","请求 TTS → 首批音频字节","音频字节 → 首批解码 PCM","解码 PCM → 播放循环"]
    values=[(b-a)/1000 for a,b in zip(points,points[1:])]
    fig,ax=plt.subplots(figsize=(14,7.6));fig.subplots_adjust(left=.29,right=.93,top=.80,bottom=.24)
    fig.suptitle("本次 9 秒问答｜补齐首次文本与音频阶段",x=.06,ha="left",fontsize=22,y=.97,color=INK)
    fig.text(.06,.91,"“请只回答，二加三等于几” → 听到“五” · 人工约 9 秒，机器首批 PCM 8.979 秒",color=MUTED)
    for i,(a,v) in enumerate(zip(points,values)):
        start=(a-zero)/1000
        ax.barh(i,v,left=start,height=.55,color=COLORS[0 if i==0 else 1 if i<2 else 2 if i<5 else 3])
        if v<.015:ax.plot(start+v,i,"|",color=INK,markersize=12)
        ax.text(start+v+.10,i,f"{v:.3f} 秒" if v else "同毫秒标记",va="center",fontsize=12,color=INK)
    ax.set_yticks(range(len(labels)),labels);ax.invert_yaxis();ax.set_xlim(0,10.6)
    ax.set_xlabel("自松键起的经过时间（秒）",labelpad=10);ax.set_ylabel("事件间隔",labelpad=14)
    ax.grid(axis="x",color=GRID);ax.set_axisbelow(True)
    for s in ax.spines.values():s.set_color(GRID)
    fig.text(.06,.105,"1.824 秒输入确认等待无法拆成网络 / ASR / 网关；3.518 秒首次文本等待也不是纯模型计算耗时。",fontsize=11,color=MUTED)
    fig.text(.06,.065,"TTS 首字节等待包含服务处理、传输与设备队列；毫秒级差值受日志取整影响，不作为独立性能结论。",fontsize=11,color=MUTED)
    fig.text(.06,.025,"人工秒表与机器时钟分辨率不同，不能用 9 − 8.979 推断扬声器硬件延迟。",fontsize=11,color=MUTED)
    save(fig,root,"03-fresh-turn-breakdown")


def main():
    ap=argparse.ArgumentParser(description=__doc__);ap.add_argument("directory",type=Path);args=ap.parse_args()
    data=json.loads((args.directory/"latency-data.json").read_text())
    flow(args.directory,data);comparisons(args.directory,data);detailed(args.directory,data)
    print("Rendered three PNG/SVG figures")


if __name__=="__main__":main()
