function githubConnectHTML(){
  return '<div class="github-connect" data-github-connect><p class="github-connect-intro">在 GitHub 确认授权后，即可选择你的仓库。无需复制令牌。</p><button type="button" class="credential-btn primary" data-github-start disabled>连接 GitHub</button><div class="github-connect-status" role="status" aria-live="polite" data-github-status>正在检查授权服务…</div></div>';
}

async function hydrateGitHubConnections(root=document){
  const hosts=[...(root.matches?.('[data-github-connect]')?[root]:[]),...root.querySelectorAll('[data-github-connect]')];
  if(!hosts.length)return;
  try{
    const capability=await api('/api/auth/github',{silent:true});
    for(const host of hosts){
      if(!host.isConnected||host.dataset.busy==='true')continue;
      host.dataset.enabled=String(!!capability.enabled);
      const button=host.querySelector('[data-github-start]'),status=host.querySelector('[data-github-status]');
      button.hidden=!capability.enabled;button.disabled=!capability.enabled;
      button.textContent='连接 GitHub';
      status.textContent=capability.enabled?'授权仅用于当前账号，可随时撤销。':'此实例已停用 GitHub 授权，可使用「访问令牌」连接仓库。';
    }
  }catch(error){
    for(const host of hosts){host.querySelector('[data-github-status]').textContent='暂时无法检查授权服务，请稍后重试。';const button=host.querySelector('[data-github-start]');button.hidden=false;button.disabled=false;button.textContent='重新检查';host.dataset.enabled='false'}
  }
}

// The async Clipboard API only exists in secure contexts, so installs opened as
// http://SERVER_IP fall back to copying from a hidden field inside the dialog.
async function copyGitHubDeviceCode(value,trigger){
  if(navigator.clipboard&&window.isSecureContext){try{await navigator.clipboard.writeText(value);return true}catch{}}
  const field=document.createElement('textarea');
  field.value=value;field.readOnly=true;field.tabIndex=-1;field.setAttribute('aria-hidden','true');
  field.style.cssText='position:fixed;top:0;left:0;width:1px;height:1px;padding:0;border:0;opacity:0';
  (trigger?.parentNode||document.body).append(field);
  field.focus({preventScroll:true});field.select();
  let copied=false;
  try{copied=document.execCommand('copy')}catch{copied=false}
  field.remove();
  trigger?.focus?.({preventScroll:true});
  return copied;
}

function selectGitHubDeviceCode(code){
  const range=document.createRange();range.selectNodeContents(code);
  const selection=window.getSelection();selection.removeAllRanges();selection.addRange(range);
}

async function startGitHubConnect(host){
  if(host.dataset.busy==='true')return;
  if(host.dataset.enabled!=='true'){await hydrateGitHubConnections(host);return}
  const button=host.querySelector('[data-github-start]'),status=host.querySelector('[data-github-status]');
  const actor=Number(state.currentUser?.id);
  host.dataset.busy='true';button.disabled=true;
  let timer,flow,deadline,active=true;
  const finish=()=>{active=false;clearTimeout(timer);host.dataset.busy='false';button.disabled=false};
  const fail=error=>{status.textContent=error.message;finish()};
  const poll=async()=>{
    if(!active)return;
    if(!host.isConnected||Number(state.currentUser?.id)!==actor){finish();return}
    if(Date.now()>=deadline){fail(new Error('授权已过期，请重新连接'));return}
    try{
      const result=await api('/api/auth/github/poll',{method:'POST',body:JSON.stringify({flowId:flow.flowId})});
      if(!active)return;
      if(!host.isConnected||Number(state.currentUser?.id)!==actor){finish();return}
      if(result.status==='connected'){
        if(typeof storeCredentialUser==='function')storeCredentialUser(result.user);
        if(typeof notifyCredentialsChanged==='function')notifyCredentialsChanged();
        state.gitTokenVerify=null;
        status.textContent=`已连接 GitHub · ${result.login}`;
        finish();
        host.dispatchEvent(new CustomEvent('github-connected',{bubbles:true}));
        if(typeof credentialWizard!=='undefined'&&credentialWizard?.kind==='gitToken')closeCredentialWizard(true);
        if(document.querySelector('#credentialPanel')&&typeof renderCredentialPanel==='function')renderCredentialPanel();
        toast(`GitHub 授权已保存 · ${result.login}`,'ok');
        return;
      }
      timer=setTimeout(poll,Math.max(5,result.interval||5)*1000);
    }catch(error){fail(error)}
  };
  try{
    status.textContent='正在获取 GitHub 授权码…';
    flow=await api('/api/auth/github/device',{method:'POST',body:'{}'});
    if(!host.isConnected||Number(state.currentUser?.id)!==actor){finish();return}
    deadline=Date.now()+flow.expiresIn*1000;
    status.replaceChildren();
    const instruction=document.createElement('p');instruction.textContent='复制授权码，然后在 GitHub 确认：';
    const code=document.createElement('strong');code.className='github-device-code';code.textContent=flow.userCode;instruction.append(code);
    const copy=document.createElement('button');copy.type='button';copy.className='button ghost small';copy.textContent='复制授权码';
    const copyCode=async trigger=>{
      if(await copyGitHubDeviceCode(flow.userCode,trigger)){copy.textContent='已复制';return}
      selectGitHubDeviceCode(code);copy.textContent='已选中，按 Ctrl/⌘+C 复制';
    };
    copy.onclick=()=>copyCode(copy);
    const link=document.createElement('a');link.href='https://github.com/login/device';link.target='_blank';link.rel='noopener noreferrer';link.className='button primary small';link.textContent='复制并前往 GitHub 授权';link.onclick=()=>{void copyCode(link)};
    const cancel=document.createElement('button');cancel.type='button';cancel.className='button ghost small';cancel.textContent='取消';cancel.onclick=()=>{finish();status.replaceChildren()};
    status.append(instruction,copy,link,cancel);
    timer=setTimeout(poll,Math.max(5,flow.interval)*1000);
  }catch(error){fail(error)}
}

function listableGitPlatform(platform){return platform==='github'||platform==='gitlab'}

// The repository picker follows the hosts configured in personal settings:
// GitHub keeps its OAuth connect flow, GitLab hosts list their repositories
// with the saved token, and anything else falls back to the manual address
// input with the reason stated inline.
function mountGitRepoPicker(host,onSelect,options={}){
  if(!host)return;
  const actor=Number(state.currentUser?.id);
  const renderManual=withConnect=>{
    host.innerHTML=(withConnect?githubConnectHTML():'')+'<p data-git-repo-note>可直接填写仓库地址；访问令牌可在个人配置中按主机保存，保存后这里会按主机列出仓库。</p><div data-git-repo-pane></div>';
    if(withConnect)hydrateGitHubConnections(host);
    options.onHostChange?.(null);
  };
  host.innerHTML='<p data-git-repo-note role="status">正在读取个人配置的 Git 主机…</p>';
  api(`/api/users/${encodeURIComponent(actor)}/git-http-credentials`,{silent:true}).then(credentials=>{
    if(!host.isConnected||Number(state.currentUser?.id)!==actor)return;
    const saved=Array.isArray(credentials)?credentials:[];
    // Plain HTTP instances and the platform-managed credential stay out of
    // the picker: neither offers a repository listing.
    const creds=saved.filter(cred=>cred&&!cred.managed&&!String(cred.host||'').startsWith('http://'));
    if(!creds.length)return renderManual(!saved.some(cred=>cred?.host==='github.com'));
    host.innerHTML=`<label class="pa-field"><span>仓库来源</span><select class="pa-input" data-git-repo-host aria-label="仓库来源主机"><option value="@manual">手动输入地址</option>${creds.map(cred=>`<option value="${escapeHTML(cred.id)}">${escapeHTML(cred.name||cred.host)} · ${escapeHTML(cred.host)}</option>`).join('')}</select></label><p data-git-repo-note hidden></p><div data-git-repo-pane></div>`;
    const select=host.querySelector('[data-git-repo-host]'),note=host.querySelector('[data-git-repo-note]'),pane=host.querySelector('[data-git-repo-pane]');
    let repositories=[],page=1,busy=false,active=null;
    const paint=hasMore=>{
      pane.innerHTML='<label class="pa-field"><span>搜索已加载的仓库</span><input class="pa-input" type="search" data-git-repo-search placeholder="仓库名 / 组织名"></label><label class="pa-field"><span>选择仓库</span><select class="pa-input" data-git-repo-select aria-label="我的仓库"><option value="">请选择仓库</option></select></label><p data-git-repo-empty hidden>未找到仓库，可手动填写地址；组织仓库可能需要管理员批准授权。</p>'+(hasMore?'<button type="button" class="button ghost small" data-git-repo-more>加载更多仓库</button>':'');
      const list=pane.querySelector('[data-git-repo-select]'),search=pane.querySelector('[data-git-repo-search]'),empty=pane.querySelector('[data-git-repo-empty]');
      const filter=()=>{
        list.replaceChildren(new Option('请选择仓库',''));
        const visible=repositories.filter(repo=>String(repo.full_name||'').toLowerCase().includes(search.value.toLowerCase()));
        for(const repository of visible){const option=document.createElement('option');option.value=repository.full_name;option.textContent=repository.full_name+(repository.private?' · 私有':'');list.append(option)}
        empty.hidden=visible.length>0;
      };
      search.oninput=filter;
      list.onchange=()=>{const repository=repositories.find(repo=>repo.full_name===list.value);if(repository)onSelect(repository)};
      const more=pane.querySelector('[data-git-repo-more]');if(more)more.onclick=()=>fetchPage(page+1);
      filter();
    };
    const fetchPage=async requested=>{
      if(!active||busy)return;
      busy=true;
      const load=pane.querySelector('[data-git-repo-load]'),more=pane.querySelector('[data-git-repo-more]');
      if(load)load.disabled=true;if(more)more.disabled=true;
      try{
        const result=await api(`/api/users/${encodeURIComponent(actor)}/git-http-credentials/${encodeURIComponent(active.id)}/repositories?page=${requested}`,{silent:true});
        if(!host.isConnected||Number(state.currentUser?.id)!==actor)return;
        page=requested;repositories=requested===1?result.repositories||[]:repositories.concat(result.repositories||[]);
        paint(!!result.hasMore);
      }catch(error){pane.textContent=error.message||'暂时无法列出仓库，请手动填写地址。'}
      finally{busy=false;if(load?.isConnected)load.disabled=false;if(more?.isConnected)more.disabled=false}
    };
    const renderFor=cred=>{
      active=cred;repositories=[];page=1;
      if(!cred){
        pane.innerHTML='';
        note.hidden=false;
        note.textContent='请直接填写仓库地址。';
        options.onHostChange?.(null);
        return;
      }
      if(!listableGitPlatform(cred.platform)){
        pane.innerHTML='';
        note.hidden=false;
        note.textContent='该平台暂不支持列出仓库，请手动填写地址。';
        options.onHostChange?.(cred);
        return;
      }
      note.hidden=true;
      pane.innerHTML=`<div><button type="button" class="button ghost small" data-git-repo-load>选择 ${escapeHTML(cred.host)} 的仓库</button></div>`;
      pane.querySelector('[data-git-repo-load]').onclick=()=>fetchPage(1);
      options.onHostChange?.(cred);
    };
    const remembered=options.rememberedHost?creds.find(cred=>cred.host===options.rememberedHost):null;
    const initial=remembered||creds.find(cred=>cred.host==='github.com')||creds[0];
    select.value=initial?initial.id:'@manual';
    select.onchange=()=>renderFor(creds.find(cred=>cred.id===select.value)||null);
    renderFor(initial||null);
  }).catch(()=>{if(host.isConnected)renderManual(true)});
  host.addEventListener('github-connected',()=>mountGitRepoPicker(host,onSelect,options),{once:true});
}

document.addEventListener('click',event=>{
  const start=event.target.closest('[data-github-start]');
  if(start)startGitHubConnect(start.closest('[data-github-connect]'));
});
