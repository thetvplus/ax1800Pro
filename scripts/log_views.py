"""Adjust the log viewers of the pinned LuCI packages, leaving logd intact."""
from pathlib import Path
import sys


def replace_once(script, old, new):
    if script.count(old) != 1:
        raise ValueError(f"Unexpected LuCI version at {old!r}")
    return script.replace(old, new)


def on_demand(script):
    # The snapshot belongs to this view only. Local filters never refetch it.
    script = replace_once(script, "poll.add(this.pollLog.bind(this));", "this.axSnapshot=null;")
    script = replace_once(script, "render(loglines){const scrollDownButton=",
                          "render(loglines){const reload=E('button',{type:'button',"
                          "class:'cbi-button cbi-button-action'},_('Refresh log'));"
                          "reload.onclick=async()=>{reload.disabled=true;this.axSnapshot=null;"
                          "try{await this.pollLog();}finally{reload.disabled=false;}};"
                          "const scrollDownButton=")
    return replace_once(script, "[scrollDownButton]", "[reload,' ',scrollDownButton]")


def system_log(script):
    script = on_demand(script)
    script = replace_once(script, "let loglines=await callLogRead(",
                          "let loglines=await (this.axSnapshot??=callLogRead(")
    script = replace_once(script, "});loglines=loglines.filter(line=>{const sevMatch",
                          "}));loglines=loglines.filter(line=>{const sevMatch")
    script = replace_once(script, "self.fetchMaxRows=Number.parseInt(filterMaxRows.value);",
                          "const rows=Number.parseInt(filterMaxRows.value);"
                          "if(rows>=1&&rows<=10000&&rows!==self.fetchMaxRows){"
                          "self.fetchMaxRows=rows;self.axSnapshot=null;}")
    script = replace_once(script, "logSeverityFilter:'any'", "logSeverityFilter:'warn+'")
    script = replace_once(
        script, "this.severity.map(([,val,label])=>(val=='any')?",
        "this.severity.concat([['warn+','warn+',_('Warning')+' '+_('and above')]])"
        ".map(([,val,label])=>(val===this.logSeverityFilter)?")
    # ubus reports a bracketed date, the logread fallback uses ctime.
    # Parse the header only. A message mentioning 'kern.err' is not an error.
    return replace_once(
        script, "const sevMatch=this.logSeverityFilter==='any'||line.includes(`.${this.logSeverityFilter}`);",
        r"const level=line.match(/^(?:\[[^\]]*\]|\S+\s+\S+\s+\d+\s+\d+:\d+:\d+\s+\d{4})\s+[\w-]+\.(\w+)(?=[:\s])/)?.[1];"
        "const sevMatch=this.logSeverityFilter==='warn+'?"
        "['emerg','alert','crit','err','warn'].includes(level):"
        "this.logSeverityFilter==='any'||level===this.logSeverityFilter;")


def kernel_log(script):
    script = on_demand(script)
    script = replace_once(script, "return fs.exec_direct('/bin/dmesg',['-r']).then(",
                          "return (this.axSnapshot??=fs.exec_direct('/bin/dmesg',['-r'])).then(")
    script = replace_once(script, "minSeverity:''", "minSeverity:'4'")
    script = replace_once(script, "this.severity.map(([val,,label])=>E('option',{value:val},label))",
                          "this.severity.map(([val,,label])=>E('option',val===this.minSeverity?"
                          "{value:val,selected:''}:{value:val},label))")
    # The low three priority bits encode severity. Smaller is more severe.
    script = replace_once(script, "lastSeverity=parseInt(tag,10);",
                          "lastSeverity=parseInt(tag,10)&7;")
    script = replace_once(script, "severity:isCont?lastSeverity:parseInt(tag,10)",
                          "severity:lastSeverity")
    return replace_once(
        script, "if(this.invertMinSeverity)\nreturn entry.severity<this.minSeverity;else\n"
        "return entry.severity>=this.minSeverity;",
        "if(this.minSeverity==='')return true;"
        "return this.invertMinSeverity?entry.severity>this.minSeverity:entry.severity<=this.minSeverity;")


if __name__ == "__main__":
    src, dest = (Path(arg) / "www/luci-static/resources" for arg in sys.argv[1:])
    for name, adapt in (("tools/views.js", system_log), ("view/status/dmesg.js", kernel_log)):
        target = dest / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(adapt((src / name).read_text(encoding="utf-8")), encoding="utf-8", newline="\n")
