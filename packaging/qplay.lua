-- QPlay playback controls. Uses the video output's native overlay at all sizes.
local mp = require "mp"
local overlay = mp.create_osd_overlay("ass-events")
local fmt, min, max, floor = string.format, math.min, math.max, math.floor
local num, str, bool = mp.get_property_number, mp.get_property, mp.get_property_bool
local green, white, faint, ink = '9BFDB1','FFFFFF','DFD8D4','1B1815'
local font = package.config:sub(1,1) == '\\' and 'Microsoft YaHei UI' or 'Noto Sans CJK SC'
local W,H,scale,x,y,shownUntil,menu,held,shown = 0,0,1,-10,-10,mp.get_time()+3,nil,nil,false
local rate,required,loading,boxes,parts,trackOffset = 0,0,true,{},{},0
local waiting=false
local function prebuffer(on)
    waiting=on
    mp.set_property_native('user-data/qplay-prebuffer',on)
    mp.set_property_bool('pause',on)
end
local function toggleBuffer()
    if not loading and required>0 then prebuffer(not waiting) end
end
mp.register_script_message('prebuffer',toggleBuffer)
mp.add_key_binding('Ctrl+b','buffer-ahead',toggleBuffer)
mp.add_periodic_timer(.4,function()
    if not waiting then return end
    if not bool('pause',false) then
        waiting=false
        mp.set_property_native('user-data/qplay-prebuffer',false)
        return
    end
    local state=mp.get_property_native('demuxer-cache-state') or {}
    if num('demuxer-cache-duration',0)>=30 or state.eof or state.idle then
        prebuffer(false)
    end
end)
local function clamp(n,a,b) return min(b,max(n,a)) end
local function time(n)
    n=floor(max(n,0))
    local hh=floor(n/3600)
    return (hh>0 and fmt("%02d:",hh) or "")..fmt("%02d:%02d",floor(n/60)%60,n%60)
end
local function speed(n)
    if n>=1000000 then return fmt("%.2f MB/s",n/1000000) end
    return fmt("%d KB/s",floor(n/1000))
end
local function short(s,limit)
    local width=0
    for i,letter in s:gmatch("()([%z\1-\127\194-\244][\128-\191]*)") do
        width=width+(#letter>1 and 1 or .57)
        if width>limit-1 then return s:sub(1,i-1)..'…' end
    end
    return s
end
local function label(a,b,t,size,color,alignment,bold)
    -- Never interpret a media name or a subtitle title as ASS.
    t=tostring(t):gsub('[%c]',' '):gsub('\\','＼'):gsub('{','｛'):gsub('}','｝')
    parts[#parts+1]=fmt('{\\an%d\\pos(%.2f,%.2f)\\fn%s\\fs%.1f\\b%d\\bord0\\shad0\\1c&H%s&}%s',
        alignment or 5,a,b,font,size*1.23,bold and 1 or 0,color or white,t)
end
local function shape(a,b,path,color,alpha)
    parts[#parts+1]=fmt('{\\an7\\pos(%.2f,%.2f)\\bord0\\shad0\\1c&H%s&\\1a&H%02X&\\p1}%s{\\p0}',
        a,b,color or white,alpha or 0,path)
end
local function rect(a,b,w,h,color,alpha,r)
    if w<=0 or h<=0 then return end
    r=min(r or 0,w/2,h/2)
    if r<1 then
        shape(a,b,fmt('m 0 0 l %.2f 0 %.2f %.2f 0 %.2f',w,w,h,h),color,alpha)
    else
        local d=r*.448
        shape(a,b,fmt('m %f 0 l %f 0 b %f 0 %f %f %f %f l %f %f b %f %f %f %f %f %f l %f %f b %f %f 0 %f 0 %f l 0 %f b 0 %f %f 0 %f 0',
            r,w-r,w-d,w,d,w,r,w,h-r,w,h-d,w-d,h,w-r,h,r,h,d,h,h-d,h-r,r,d,d,r),color,alpha)
    end
end
local function dot(a,b,r,color,alpha) rect(a-r,b-r,2*r,2*r,color,alpha,r) end
local function area(id,l,t,r,b,click)
    local hot=x>=l and x<=r and y>=t and y<=b
    boxes[#boxes+1]={id=id,l=l,t=t,r=r,b=b,click=click}
    return hot
end
local function hit()
    for i=#boxes,1,-1 do
        local h=boxes[i]
        if x>=h.l and x<=h.r and y>=h.t and y<=h.b then return h end
    end
end
local function color(hot) return hot and green or white end
local icons={
    play='m 3 1 b 3 0 4 0 5 1 l 21 11 b 22 12 22 13 21 14 l 5 24 b 4 25 3 24 3 23',
    pause='m 4 2 l 9 2 9 22 4 22 m 15 2 l 20 2 20 22 15 22',
    back='m 3 12 l 14 1 16 3 7 12 16 21 14 23',
    fullscreen='m 2 2 l 10 2 10 4 4 4 4 10 2 10 m 14 2 l 22 2 22 10 20 10 20 4 14 4 m 2 14 l 4 14 4 20 10 20 10 22 2 22 m 20 14 l 22 14 22 22 14 22 14 20 20 20',
    restore='m 2 8 l 8 8 8 2 10 2 10 10 2 10 m 14 2 l 16 2 16 8 22 8 22 10 14 10 m 2 14 l 10 14 10 22 8 22 8 16 2 16 m 14 14 l 22 14 22 16 16 16 16 22 14 22',
    sound='m 1 8 l 6 8 12 3 12 21 6 16 1 16 m 15 8 b 18 10 18 14 15 16 l 16 18 b 21 14 21 10 16 6 m 18 4 b 24 8 24 16 18 20 l 20 21 b 26 16 26 8 20 3',
    muted='m 1 8 l 6 8 12 3 12 21 6 16 1 16 m 15 9 l 16.5 7.5 19.5 10.5 22.5 7.5 24 9 21 12 24 15 22.5 16.5 19.5 13.5 16.5 16.5 15 15 18 12',
    rewind='m 2 12 l 12 4 12 20 m 12 12 l 22 4 22 20',
    forward='m 2 4 l 12 12 2 20 m 12 4 l 22 12 12 20',
    audio='m 1 10 l 3 10 3 14 1 14 m 6 5 l 8 5 8 19 6 19 m 11 1 l 13 1 13 23 11 23 m 16 7 l 18 7 18 17 16 17 m 21 9 l 23 9 23 15 21 15',
    sub='m 1 3 l 23 3 23 21 1 21 m 3 5 l 3 19 21 19 21 5 m 6 10 l 11 10 11 12 6 12 m 13 10 l 18 10 18 12 13 12 m 6 14 l 18 14 18 16 6 16'
}
local tip
local function icon(id,a,b,what,fn)
    local hot=area(id,a-19,b-19,a+19,b+19,fn)
    shape(a-12,b-12,icons[id],color(hot))
    if hot then tip={a,what} end
end
local function seek(fraction)
    mp.commandv('seek',clamp(fraction,0,1)*100,'absolute-percent+exact')
end
local function showMenu(id)
    menu=menu~=id and id or nil
    trackOffset=0
end
local function tracks(kind)
    local items={}
    if kind=='sub' then items[1]={name="关闭字幕",id='no',selected=str('sid','no')=='no'} end
    for _,tr in ipairs(mp.get_property_native('track-list',{})) do
        if tr.type==kind then
            local name=tr.title or tr.lang or (kind=='sub' and '字幕' or '音轨')
            if tr.lang and tr.title then name=name..' · '..tr.lang end
            items[#items+1]={name=tr.id..'  '..short(name,13),id=tostring(tr.id),selected=tr.selected}
        end
    end
    return items
end
local function panel(anchor,kind,duration,cache)
    local items,head,width,select={},'',195,nil
    if kind=='speed' then
        head='播放速度'
        for _,v in ipairs({2,1.75,1.5,1.25,1,0.75,0.5}) do
            items[#items+1]={name=(v==1 and '正常速度' or v..' 倍速'),id=v,selected=math.abs(num('speed',1)-v)<.01}
        end
        select=function(id) mp.set_property_number('speed',id) end
    elseif kind=='sub' or kind=='audio' then
        head=kind=='sub' and '字幕选择' or '音轨选择'
        width=268
        items=tracks(kind)
        if #items==0 then items={{name='暂无可用音轨'}} end
        select=function(id) mp.set_property(kind=='sub' and 'sid' or 'aid',id) end
    elseif kind=='quality' then
        head='原画播放'
        width=265
        local dimensions=fmt('%d × %d',num('width',0),num('height',0))
        items={{name=dimensions..'    '..str('video-format',''):upper(),selected=true},
            {name='已缓冲   '..floor(cache)..' 秒'}}
        if required>0 then
            items[#items+1]={name='平均需要   '..speed(required)}
            items[#items+1]={name='实时读取   '..speed(rate)}
        end
        items[#items+1]={name='解码   '..str('hwdec-current','no'):gsub('^no$','软件解码')}
        if required>0 then
            items[#items+1]={name=waiting and '立即播放' or '预缓冲 30 秒',id='buffer',selected=true}
            select=toggleBuffer
        end
    end
    local rows=min(#items,max(1,min(8,floor((H-164)/34))))
    trackOffset=clamp(trackOffset,0,max(0,#items-rows))
    local left=clamp(anchor-width/2,14,W-width-14)
    local height=rows*34+55
    local top=H-92-height
    rect(left,top,width,height,'211D19',10,12)
    area('panel',left,top,left+width,top+height,function()end)
    label(left+17,top+23,head,16,white,4,true)
    if rows<#items then label(left+width-15,top+23,'滚轮翻页',12,faint,6) end
    for i=1,rows do
        local t=items[trackOffset+i]
        local cy=top+57+(i-1)*34
        if select and t.id then
            local active=area('opt',left+6,cy-16,left+width-6,cy+16,function()
                select(t.id)
                menu=nil
            end)
            if active then rect(left+6,cy-16,width-12,32,'393632',0,6) end
        end
        label(left+18,cy,t.name,15,t.selected and green or faint,4)
        if t.selected then dot(left+width-20,cy,3,green) end
    end
end

local function draw()
    local ow,oh=mp.get_osd_size()
    if not ow or ow<=0 or not oh or oh<=0 then return end
    scale=min(ow/610,oh/295,clamp(ow/1250,1,1.85))
    W,H=ow/scale,oh/scale
    overlay.res_x,overlay.res_y=floor(W+.5),floor(H+.5)
    local mx,my=mp.get_mouse_pos()
    x,y=mx/scale,my/scale
    local paused=bool('pause',false)
    local buffering=bool('paused-for-cache',false)
    local duration,pos,cache=num('duration',0),num('time-pos',0),num('demuxer-cache-duration',0)
    local active=mp.get_time()<shownUntil or menu~=nil or held~=nil or paused
    boxes,parts,tip={},{},nil
    if not active and not (buffering or loading) then
        if shown then overlay:remove();shown=false end
        return
    end
    shown=true
    local compact=W<864
    local gutter=compact and 19 or 27
    local center=H-35
    local space=W-2*gutter
    local ty=H-70
    if buffering or loading then
        local cy=H/2-12
        rect(W/2-134,cy-42,268,98,'120F0C',38,18)
        for i=0,11 do
            local angle=math.pi*i/6
            dot(W/2+13*math.sin(angle),cy-9-13*math.cos(angle),2.7,green,((floor(mp.get_time()*13)-i)%12)*17)
        end
        local text=loading and '正在打开原片' or fmt('正在缓冲  %d%%',num('cache-buffering-state',0))
        if rate>0 then text=text..'  ·  '..speed(rate) end
        label(W/2,cy+26,text,16,white)
    end
    if active then
        for i=1,20 do
            local f=i/20
            local shade=floor(255-48*(1.04-f))
            rect(0,H-150*f,W,150*f+1,'0F0C0A',shade)
            rect(0,0,W,98*f,'0F0C0A',floor(255-40*(1.04-f)))
        end
        local back=area('back',0,0,56,58,function()mp.commandv('quit')end)
        shape(gutter-6,17,icons.back,color(back))
        local title=str('media-title','原映')
        local info
        if required>0 then
            info=speed(rate)..'    ·    已缓冲 '..floor(cache)..' 秒'
        elseif not loading then info='本地原片' end
        local limit=(W-2*gutter-34-(info and 250 or 0))/20
        label(gutter+28,29,short(title,limit),18,white,4,true)
        if info then label(W-gutter,29,info,14,faint,6) end
        if paused and not buffering and not loading then
            dot(W/2,H/2,29,'140F0C',60)
            shape(W/2-10,H/2-12,icons.play,green)
            if waiting then
                rect(W/2-102,H/2+38,204,32,'140F0C',34,7)
                label(W/2,H/2+54,fmt('预缓冲中   %d / 30 秒',floor(cache)),15,green)
            end
        end
        local over=area("seek",gutter-6,ty-13,W-gutter+6,ty+13,function()end)
        local target=clamp((x-gutter)/space,0,1)
        local progress=duration>0 and clamp(pos/duration,0,1) or 0
        local buffered=duration>0 and clamp((pos+cache)/duration,progress,1) or 0
        if held=='seek' then progress=target end
        local h=(over or held=='seek') and 6 or 4
        rect(gutter,ty-h/2,space,h,'EDE7E5',183,h/2)
        rect(gutter,ty-h/2,buffered*space,h,'F4F1EF',95,h/2)
        rect(gutter,ty-h/2,progress*space,h,green,0,h/2)
        local px=gutter+progress*space
        dot(px,ty,8,green,190)
        dot(px,ty,5,white)
        if (over or held=='seek') and not menu then
            tip={x,time(duration*target)}
        end
        local l=gutter+12
        icon(paused and 'play' or 'pause',l,center,paused and '继续播放' or '暂停',function()mp.commandv('cycle','pause')end)
        if not compact then
            icon('rewind',l+46,center,'快退 10 秒',function()mp.commandv('seek','-10','relative+exact')end)
            icon('forward',l+90,center,'快进 10 秒',function()mp.commandv('seek','10','relative+exact')end)
            l=l+90
        end
        label(l+32,center,time(progress*duration)..'  /  '..time(duration),15,white,4)
        local right=W-gutter-11
        local full=bool('fullscreen',false)
        icon(full and 'restore' or 'fullscreen',right,center,full and '退出全屏' or '全屏',function()mp.commandv('cycle','fullscreen')end)
        local vol=num('volume',100)
        local muted=bool('mute',false) or vol<=0
        local vx=right-45
        if not compact then
            vx=vx-83
            local left=vx+20
            local frac=muted and 0 or clamp(vol/100,0,1)
            rect(left,center-2,66,4,white,166,2)
            rect(left,center-2,66*frac,4,white,0,2)
            dot(left+66*frac,center,4,white)
            if area('volume',left-2,center-14,left+68,center+14,function()end) or held=='volume' then
                tip={vx+52,fmt('音量  %d%%',vol)}
            end
        end
        icon(muted and 'muted' or 'sound',vx,center,muted and '取消静音' or '静音',function()mp.commandv('cycle','mute')end)
        local ax=vx-47
        icon('audio',ax,center,'音轨',function()showMenu('audio')end)
        icon('sub',ax-47,center,'字幕',function()showMenu('sub')end)
        local sx=ax-103
        local overSpeed=area('speed',sx-31,center-18,sx+31,center+18,function()showMenu('speed')end)
        local v=num('speed',1)
        label(sx,center,v==1 and '倍速' or fmt('%g×',v),16,color(overSpeed or menu=='speed'),5,true)
        local qx=sx-69
        local overQ=area('quality',qx-30,center-18,qx+30,center+18,function()showMenu('quality')end)
        rect(qx-27,center-13,54,26,green,overQ and 174 or 214,6)
        label(qx,center,'原画',15,green,5,true)
        if menu then
            panel(({sub=ax-47,audio=ax,speed=sx,quality=qx})[menu],menu,duration,cache)
        elseif tip then
            local cx=clamp(tip[1],69,W-69)
            rect(cx-53,ty-48,106,32,'211D19',10,8)
            label(cx,ty-32,tip[2],14,white)
        end
    end
    overlay.data=table.concat(parts,'\n')
    overlay:update()
end

local function awake()
    shownUntil=mp.get_time()+2.8
end
local function adjustVolume()
    local left=W-27-11-45-83+20
    mp.set_property_bool('mute',false)
    mp.set_property_number('volume',floor(100*clamp((x-left)/66,0,1)+.5))
end
local function drag()
    awake()
    local mx=mp.get_mouse_pos()
    x=mx/scale
    if held=='volume' then adjustVolume() end
    draw()
end
local pending
local function click(e)
    awake()
    draw()
    local target=hit()
    if e.event=='down' or e.event=='press' then
        if target and (target.id=='seek' or target.id=='volume') then
            held=target.id
            menu=nil
            if held=='volume' then adjustVolume() end
        elseif target then
            target.click()
            if target.id~='panel' and target.id~='speed' and target.id~='sub' and target.id~='audio' and target.id~='quality' then menu=nil end
        elseif menu then
            menu=nil
        else
            if pending then pending:kill() end
            pending=mp.add_timeout(.24,function() mp.commandv('cycle','pause');pending=nil end)
        end
    end
    if e.event=='up' or e.event=='press' or e.canceled then
        local gutter=W<880 and 19 or 27
        if held=='seek' and not e.canceled then seek((x-gutter)/(W-2*gutter)) end
        held=nil
    end
    draw()
end
local function stepVolume(d)
    awake()
    local volume=clamp(num('volume',100)+d*5,0,100)
    mp.set_property_bool('mute',false)
    mp.set_property_number('volume',volume)
    mp.osd_message(fmt('音量  %.0f%%',volume),.6)
    draw()
end
local function wheel(d)
    if menu and (menu=='audio' or menu=='sub' or menu=='speed') then
        awake()
        trackOffset=trackOffset-d
        draw()
    else
        stepVolume(d)
    end
end
mp.register_script_message('transfer',function(r,need)
    rate=tonumber(r) or 0
    required=tonumber(need) or 0
end)
mp.register_event('file-loaded',function()loading=false;awake();draw()end)
mp.register_event('playback-restart',function()loading=false;draw()end)
mp.add_forced_key_binding('mouse_move','move',drag)
mp.add_forced_key_binding('MBTN_LEFT','select',click,{complex=true})
mp.add_forced_key_binding('MBTN_LEFT_DBL','double',function()
    if pending then pending:kill();pending=nil end
    if not hit() then mp.commandv('cycle','fullscreen') end
end)
mp.add_forced_key_binding('WHEEL_UP','louder',function()wheel(1)end)
mp.add_forced_key_binding('WHEEL_DOWN','quieter',function()wheel(-1)end)
mp.add_forced_key_binding('UP','volume-up',function()stepVolume(1)end,{repeatable=true})
mp.add_forced_key_binding('DOWN','volume-down',function()stepVolume(-1)end,{repeatable=true})
mp.add_forced_key_binding('ESC','esc',function()
    if menu then menu=nil else mp.set_property_bool('fullscreen',false) end
    awake()
end)
mp.observe_property('osd-dimensions','native',draw)
mp.add_periodic_timer(.125,draw)
